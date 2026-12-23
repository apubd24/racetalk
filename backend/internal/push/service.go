package push

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/security"
)

// Config is edited in Global Admin > Mobile push ("push.config"); the two private keys are stored
// sealed in "push.fcm" (service account JSON) and "push.apns" (.p8 key).
type Config struct {
	FCMProjectID   string `json:"fcm_project_id"`
	APNsTeamID     string `json:"apns_team_id"`
	APNsKeyID      string `json:"apns_key_id"`
	APNsBundleID   string `json:"apns_bundle_id"`
	APNsProduction bool   `json:"apns_production"`
	WaitSeconds    int    `json:"wait_seconds"` // how long a call waits for a woken app to register
}

var SecretKeys = []string{"push.fcm", "push.apns"}

type Service struct {
	DB     db.Querier
	Sealer *security.Sealer
	// Senders can be set directly (tests); otherwise they are built from the settings.
	FCMOverride, APNsOverride Sender

	mu       sync.Mutex
	at       time.Time
	cfg      Config
	fcm      Sender
	apns     Sender
	buildErr map[string]string
}

func defaults() Config {
	c := Config{FCMProjectID: os.Getenv("PUSH_FCM_PROJECT_ID"), APNsTeamID: os.Getenv("PUSH_APNS_TEAM_ID"),
		APNsKeyID: os.Getenv("PUSH_APNS_KEY_ID"), APNsBundleID: os.Getenv("PUSH_APNS_BUNDLE_ID"),
		APNsProduction: os.Getenv("PUSH_APNS_PRODUCTION") == "true", WaitSeconds: 8}
	return c
}

// Load returns the config, which secrets are set, and rebuilds the senders (cached 15 s).
func (s *Service) load(ctx context.Context) (Config, Sender, Sender, map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.at.IsZero() && time.Since(s.at) < 15*time.Second {
		return s.cfg, s.fcm, s.apns, s.buildErr
	}
	c := defaults()
	var raw []byte
	if s.DB.QueryRow(ctx, `SELECT value FROM platform_settings WHERE key='push.config'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &c)
	}
	if c.WaitSeconds < 3 || c.WaitSeconds > 20 {
		c.WaitSeconds = 8
	}
	keys := map[string]string{"push.fcm": os.Getenv("PUSH_FCM_SERVICE_ACCOUNT"), "push.apns": os.Getenv("PUSH_APNS_KEY")}
	if rows, err := s.DB.Query(ctx, `SELECT key, secret FROM platform_settings WHERE key = ANY($1) AND secret IS NOT NULL`, SecretKeys); err == nil {
		for rows.Next() {
			var k string
			var sec []byte
			if rows.Scan(&k, &sec) == nil {
				if v, err := s.Sealer.Open(sec); err == nil && v != "" {
					keys[k] = v
				}
			}
		}
		rows.Close()
	}
	errs := map[string]string{}
	var fcm, apns Sender
	if keys["push.fcm"] != "" {
		if f, err := NewFCM(keys["push.fcm"], c.FCMProjectID); err != nil {
			errs["fcm"] = err.Error()
		} else {
			fcm = f
			if c.FCMProjectID == "" {
				c.FCMProjectID = f.ProjectID
			}
		}
	}
	if keys["push.apns"] != "" {
		if a, err := NewAPNs(keys["push.apns"], c.APNsTeamID, c.APNsKeyID, c.APNsBundleID, c.APNsProduction); err != nil {
			errs["apns"] = err.Error()
		} else {
			apns = a
		}
	}
	if s.FCMOverride != nil {
		fcm = s.FCMOverride
	}
	if s.APNsOverride != nil {
		apns = s.APNsOverride
	}
	s.cfg, s.fcm, s.apns, s.buildErr, s.at = c, fcm, apns, errs, time.Now()
	return c, fcm, apns, errs
}

func (s *Service) Forget() {
	s.mu.Lock()
	s.at = time.Time{}
	s.mu.Unlock()
}

// WakeUsers lists, for a dial instruction, which of these SIP users have an app with a push token.
func WakeUsers(ctx context.Context, q db.Querier, users []string) []string {
	rows, err := q.Query(ctx, `SELECT DISTINCT e.sip_username FROM extensions e JOIN extension_devices d ON d.extension_id=e.id
		WHERE e.sip_username = ANY($1) AND d.push_token IS NOT NULL AND d.push_token <> ''`, users)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if rows.Scan(&u) == nil {
			out = append(out, u)
		}
	}
	return out
}

// appRegistered: the app keeps a SIP registration only while it is open (it unregisters when it
// goes to the background), so a live contact from the app means no push is needed.
const appContact = `EXISTS (SELECT 1 FROM ps_contacts c WHERE c.endpoint=e.sip_username AND c.user_agent LIKE 'raceTalk-mobile%'
	AND (c.expiration_time IS NULL OR c.expiration_time > extract(epoch from now())))`

// Wake pushes every app device of these users that is not registered right now. It returns how
// many seconds the dialplan should wait for them (0 = nothing sent).
func (s *Service) Wake(ctx context.Context, tenantID string, users []string, callID, caller, callerName string) (int, error) {
	if callID == "" || len(users) == 0 {
		return 0, errors.New("call and users are required")
	}
	cfg, fcm, apns, _ := s.load(ctx)
	rows, err := s.DB.Query(ctx, `SELECT d.id, d.push_kind, d.push_token, e.sip_username, e.number, t.slug
		FROM extension_devices d JOIN extensions e ON e.id=d.extension_id JOIN tenants t ON t.id=e.tenant_id
		WHERE e.tenant_id=$1 AND e.sip_username = ANY($2) AND d.push_token IS NOT NULL AND d.push_token <> ''
		  AND d.push_failures < 5 AND NOT `+appContact, tenantID, users)
	if err != nil {
		return 0, err
	}
	type dev struct{ id, kind, token, user, ext, slug string }
	var devs []dev
	for rows.Next() {
		var d dev
		if rows.Scan(&d.id, &d.kind, &d.token, &d.user, &d.ext, &d.slug) == nil {
			devs = append(devs, d)
		}
	}
	rows.Close()
	sent := 0
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, d := range devs {
		var snd Sender
		switch d.kind {
		case "fcm":
			snd = fcm
		case "apns_voip":
			snd = apns
		}
		wg.Add(1)
		go func(d dev, snd Sender) {
			defer wg.Done()
			status, msg := "sent", ""
			if snd == nil {
				status, msg = "failed", d.kind+" is not set up in Global Admin"
			} else {
				c, cancel := context.WithTimeout(ctx, 4*time.Second)
				err := snd.Send(c, d.token, Message{CallID: callID, Caller: caller, CallerName: callerName, Extension: d.ext, Tenant: d.slug, SentAt: time.Now().Unix()})
				cancel()
				if err != nil {
					status, msg = "failed", err.Error()
					if errors.Is(err, ErrBadToken) {
						s.DB.Exec(ctx, `UPDATE extension_devices SET push_token=NULL WHERE id=$1`, d.id)
					} else {
						s.DB.Exec(ctx, `UPDATE extension_devices SET push_failures=push_failures+1 WHERE id=$1`, d.id)
					}
				} else {
					s.DB.Exec(ctx, `UPDATE extension_devices SET push_failures=0, push_ok_at=now() WHERE id=$1`, d.id)
				}
			}
			s.DB.Exec(ctx, `INSERT INTO push_wakes(call_id,tenant_id,device_id,sip_username,kind,status,error) VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''))`,
				callID, tenantID, d.id, d.user, d.kind, status, msg)
			if status == "sent" {
				mu.Lock()
				sent++
				mu.Unlock()
			} else {
				slog.Warn("push wake failed", "kind", d.kind, "err", msg)
			}
		}(d, snd)
	}
	wg.Wait()
	if sent == 0 {
		return 0, nil
	}
	return cfg.WaitSeconds, nil
}

// Ready says whether the dialplan can stop waiting: every woken device has registered (or
// declined / answered elsewhere).
func (s *Service) Ready(ctx context.Context, callID string) bool {
	var waiting int
	s.DB.QueryRow(ctx, `SELECT count(*) FROM push_wakes w JOIN extensions e ON e.sip_username=w.sip_username
		WHERE w.call_id=$1 AND w.status IN ('sent','answered') AND NOT `+appContact, callID).Scan(&waiting)
	return waiting == 0
}

// DeviceEvent records the user's choice on the call screen before the app registered.
func (s *Service) DeviceEvent(ctx context.Context, deviceKey, callID, event string) error {
	if event != "declined" && event != "answered" {
		return errors.New("event must be declined or answered")
	}
	tag, err := s.DB.Exec(ctx, `UPDATE push_wakes w SET status=$3 FROM extension_devices d
		WHERE w.device_id=d.id AND d.device_key_hash=$1 AND w.call_id=$2 AND w.status IN ('sent','answered')`,
		security.SHA256Hex(deviceKey), callID, event)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("no such call for this device")
	}
	return nil
}

// Prune keeps 30 days of wake history.
func (s *Service) Prune(ctx context.Context) {
	s.DB.Exec(ctx, `DELETE FROM push_wakes WHERE created_at < now() - interval '30 days'`)
}

func splitUsers(v string) []string {
	var out []string
	for _, u := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '~' }) {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}
