// Package pbx owns extensions (PJSIP realtime), agents, queues, ring groups, time rules,
// flows (IVR), inbound routes and numbers. Only this package writes the ps_* tables.
package pbx

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
)

// Realm used for SIP digest; Kamailio edge uses the same realm.
var Realm = "racetalk"

var countSQL = map[string]string{
	"extensions": `SELECT count(*) FROM extensions WHERE tenant_id=$1 AND status='active'`,
	"agents":     `SELECT count(*) FROM agents WHERE tenant_id=$1`,
	"queues":     `SELECT count(*) FROM queues WHERE tenant_id=$1`,
	"ivrs":       `SELECT count(*) FROM flows WHERE tenant_id=$1 AND kind='ivr'`,
	"dids":       `SELECT count(*) FROM dids WHERE tenant_id=$1 AND status IN ('assigned','reserved')`,
	"campaigns":  `SELECT count(*) FROM campaigns WHERE tenant_id=$1 AND status NOT IN ('completed','cancelled')`,
	"ai_agents":  `SELECT count(*) FROM ai_agents WHERE tenant_id=$1`,
}

// CheckLimit returns 402 limit_reached when the tenant is at its package limit for key.
func CheckLimit(ctx context.Context, q db.Querier, tenantID, key string) error {
	plan, err := billing.PlanOf(ctx, q, tenantID)
	if err != nil {
		return httpx.PaymentRequired("no_subscription", "no active subscription")
	}
	limit, ok := plan.Limits[key]
	if !ok {
		return nil
	}
	var n int
	if err := q.QueryRow(ctx, countSQL[key], tenantID).Scan(&n); err != nil {
		return err
	}
	if n >= limit {
		return httpx.PaymentRequired("limit_reached", fmt.Sprintf("your package allows %d %s; upgrade or buy an add-on", limit, key))
	}
	return nil
}

type Extension struct {
	ID          string  `json:"id"`
	Number      string  `json:"number"`
	Name        string  `json:"name"`
	SIPUsername string  `json:"sip_username"`
	Voicemail   bool    `json:"voicemail"`
	DND         bool    `json:"dnd"`
	Recording   bool    `json:"recording"`
	ForwardTo   *string `json:"forward_to,omitempty"`
	Status      string  `json:"status"`
	Online      bool    `json:"online"`
}

var extNumRe = regexp.MustCompile(`^[0-9]{2,6}$`)

func md5Cred(user, pass string) string {
	h := md5.Sum([]byte(user + ":" + Realm + ":" + pass))
	return hex.EncodeToString(h[:])
}

// CreateExtension creates the extension and its PJSIP realtime endpoint/auth/aor. Returns the plain secret once.
func CreateExtension(ctx context.Context, tx pgx.Tx, s *security.Sealer, tenantID, slug, number, name string) (*Extension, string, error) {
	if !extNumRe.MatchString(number) {
		return nil, "", httpx.BadRequest("extension number must be 2-6 digits")
	}
	if err := CheckLimit(ctx, tx, tenantID, "extensions"); err != nil {
		return nil, "", err
	}
	secret := security.SIPSecret()
	e := &Extension{Number: number, Name: name, SIPUsername: slug + "_" + number, Voicemail: true, Status: "active"}
	err := tx.QueryRow(ctx, `INSERT INTO extensions(tenant_id,number,name,sip_username,secret_enc) VALUES ($1,$2,$3,$4,$5) RETURNING id`,
		tenantID, number, name, e.SIPUsername, s.Seal(secret)).Scan(&e.ID)
	if db.IsUniqueViolation(err) {
		return nil, "", httpx.Conflict("extension " + number + " already exists")
	}
	if err != nil {
		return nil, "", err
	}
	if err := writePJSIP(ctx, tx, tenantID, slug, e, secret); err != nil {
		return nil, "", err
	}
	return e, secret, nil
}

func writePJSIP(ctx context.Context, tx pgx.Tx, tenantID, slug string, e *Extension, secret string) error {
	id := e.SIPUsername
	if _, err := tx.Exec(ctx, `INSERT INTO ps_aors(id) VALUES ($1) ON CONFLICT (id) DO NOTHING`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ps_auths(id,auth_type,username,md5_cred,realm) VALUES ($1,'md5',$1,$2,$3)
		ON CONFLICT (id) DO UPDATE SET md5_cred=EXCLUDED.md5_cred`, id, md5Cred(id, secret), Realm); err != nil {
		return err
	}
	// Media is plain RTP toward Asterisk; RTPengine on the Kamailio edge bridges WebRTC/SRTP.
	_, err := tx.Exec(ctx, `INSERT INTO ps_endpoints(id,aors,auth,context,callerid,set_var,accountcode,mailboxes)
		VALUES ($1,$1,$1,'rt-pbx',$2,$3,$4,$5)
		ON CONFLICT (id) DO UPDATE SET callerid=EXCLUDED.callerid`,
		id, fmt.Sprintf(`"%s" <%s>`, e.Name, e.Number), "RT_TENANT="+tenantID, slug, e.Number+"@"+slug)
	return err
}

// RotateSecret issues a new SIP secret (old devices must re-provision).
func RotateSecret(ctx context.Context, tx pgx.Tx, s *security.Sealer, tenantID, extID string) (string, error) {
	var user string
	if err := tx.QueryRow(ctx, `SELECT sip_username FROM extensions WHERE id=$1 AND tenant_id=$2`, extID, tenantID).Scan(&user); err != nil {
		return "", httpx.ErrNotFound
	}
	secret := security.SIPSecret()
	if _, err := tx.Exec(ctx, `UPDATE extensions SET secret_enc=$2 WHERE id=$1`, extID, s.Seal(secret)); err != nil {
		return "", err
	}
	_, err := tx.Exec(ctx, `UPDATE ps_auths SET md5_cred=$2 WHERE id=$1`, user, md5Cred(user, secret))
	return secret, err
}

func DeleteExtension(ctx context.Context, tx pgx.Tx, tenantID, extID string) error {
	var user string
	if err := tx.QueryRow(ctx, `UPDATE extensions SET status='disabled' WHERE id=$1 AND tenant_id=$2 RETURNING sip_username`, extID, tenantID).Scan(&user); err != nil {
		return httpx.ErrNotFound
	}
	for _, t := range []string{"ps_endpoints", "ps_auths", "ps_aors"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE id=$1`, user); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `DELETE FROM ps_contacts WHERE endpoint=$1`, user)
	return err
}

func CreateAgent(ctx context.Context, tx pgx.Tx, tenantID, name string, extID, userID *string) (string, error) {
	if err := CheckLimit(ctx, tx, tenantID, "agents"); err != nil {
		return "", err
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO agents(tenant_id,name,extension_id,user_id) VALUES ($1,$2,$3,$4) RETURNING id`, tenantID, name, extID, userID).Scan(&id)
	if db.IsUniqueViolation(err) {
		return "", httpx.Conflict("agent " + name + " already exists")
	}
	return id, err
}

func CreateQueue(ctx context.Context, tx pgx.Tx, tenantID, name, strategy string, agentIDs []string) (string, error) {
	if err := CheckLimit(ctx, tx, tenantID, "queues"); err != nil {
		return "", err
	}
	if strategy == "" {
		strategy = "round_robin"
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO queues(tenant_id,name,strategy) VALUES ($1,$2,$3) RETURNING id`, tenantID, name, strategy).Scan(&id)
	if db.IsUniqueViolation(err) {
		return "", httpx.Conflict("queue " + name + " already exists")
	}
	if err != nil {
		return "", err
	}
	return id, SetQueueMembers(ctx, tx, tenantID, id, agentIDs)
}

func SetQueueMembers(ctx context.Context, tx pgx.Tx, tenantID, queueID string, agentIDs []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM queue_members WHERE queue_id=$1`, queueID); err != nil {
		return err
	}
	for i, a := range agentIDs {
		tag, err := tx.Exec(ctx, `INSERT INTO queue_members(queue_id,agent_id,penalty)
			SELECT $1, id, $3 FROM agents WHERE id=$2 AND tenant_id=$4`, queueID, a, i, tenantID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.BadRequest("unknown agent " + a)
		}
	}
	return nil
}

func CreateTimeRule(ctx context.Context, tx pgx.Tx, tenantID, name string, spec map[string]any) (string, error) {
	j, _ := json.Marshal(spec)
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO time_rules(tenant_id,name,spec) VALUES ($1,$2,$3)
		ON CONFLICT (tenant_id,name) DO UPDATE SET spec=EXCLUDED.spec RETURNING id`, tenantID, name, j).Scan(&id)
	return id, err
}

func CreateFlow(ctx context.Context, tx pgx.Tx, tenantID, kind, name string, def any, published bool, timeRuleID *string) (string, error) {
	if kind == "ivr" {
		if err := CheckLimit(ctx, tx, tenantID, "ivrs"); err != nil {
			return "", err
		}
	}
	j, err := json.Marshal(def)
	if err != nil {
		return "", err
	}
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO flows(tenant_id,kind,name,definition,published,time_rule_id) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`,
		tenantID, kind, name, j, published, timeRuleID).Scan(&id)
	if db.IsUniqueViolation(err) {
		return "", httpx.Conflict(kind + " " + name + " already exists")
	}
	return id, err
}

var routeTargets = map[string]string{
	"flow": "flows", "extension": "extensions", "queue": "queues", "ring_group": "ring_groups", "ai_agent": "ai_agents", "voicemail": "extensions",
}

func SetInboundRoute(ctx context.Context, tx pgx.Tx, tenantID, didID, targetType, targetID string) error {
	tbl, ok := routeTargets[targetType]
	if !ok {
		return httpx.BadRequest("unknown target type")
	}
	var ok2 bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+tbl+` WHERE id=$1 AND tenant_id=$2)`, targetID, tenantID).Scan(&ok2); err != nil || !ok2 {
		return httpx.BadRequest("target not found")
	}
	tag, err := tx.Exec(ctx, `INSERT INTO inbound_routes(tenant_id,did_id,target_type,target_id)
		SELECT $1,$2,$3,$4 WHERE EXISTS (SELECT 1 FROM dids WHERE id=$2 AND tenant_id=$1)
		ON CONFLICT (did_id) DO UPDATE SET target_type=EXCLUDED.target_type, target_id=EXCLUDED.target_id`, tenantID, didID, targetType, targetID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.BadRequest("number not owned by tenant")
	}
	return nil
}
