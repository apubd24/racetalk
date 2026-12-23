package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/security"
)

// Service owns the node registry and routing decisions.
type Service struct {
	D   *app.Deps
	Sel *Selector
	// KamailioRPC: Kamailio JSON-RPC URLs (http://10.20.0.11:5071/RPC) told to reload the
	// dispatcher table after a change. Empty = Kamailio reloads on its own timer.
	KamailioRPC []string
	HTTP        *http.Client

	mu       sync.Mutex
	nodes    []Node
	policies map[string]Policy
	loadedAt time.Time
	routed   map[string]int64
}

func NewService(d *app.Deps, rpc []string) *Service {
	return &Service{D: d, Sel: NewSelector(), KamailioRPC: rpc, routed: map[string]int64{},
		HTTP: &http.Client{Timeout: 3 * time.Second}}
}

const nodeCols = `id,name,site,pools,sip_uri,ari_url,ari_user,ari_secret,weight,priority,max_channels,state,healthy,
	health_reason,fail_count,active_channels,asterisk_version,last_check_at,last_ok_at,routed_total`

func (s *Service) loadNodes(ctx context.Context) ([]Node, error) {
	rows, err := s.D.DB.Query(ctx, `SELECT `+nodeCols+` FROM media_nodes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Node
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.ID, &n.Name, &n.Site, &n.Pools, &n.SIPURI, &n.ARIURL, &n.ARIUser, &n.ariSecret, &n.Weight, &n.Priority,
			&n.MaxChannels, &n.State, &n.Healthy, &n.HealthReason, &n.FailCount, &n.ActiveChannels, &n.AsteriskVersion,
			&n.LastCheckAt, &n.LastOKAt, &n.RoutedTotal); err != nil {
			return nil, err
		}
		n.ARISecretSet = len(n.ariSecret) > 0
		n.LoadPct = n.load()
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Service) loadPolicies(ctx context.Context) (map[string]Policy, error) {
	rows, err := s.D.DB.Query(ctx, `SELECT pool,algorithm,sticky_tenant,high_water_pct,resume_pct,max_attempts,failover_codes,fallback_pool,updated_at
		FROM distribution_policies`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Policy{}
	for rows.Next() {
		var p Policy
		if err := rows.Scan(&p.Pool, &p.Algorithm, &p.StickyTenant, &p.HighWaterPct, &p.ResumePct, &p.MaxAttempts, &p.FailoverCodes,
			&p.FallbackPool, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out[p.Pool] = p
	}
	return out, rows.Err()
}

// snapshot returns nodes and policies, cached for 2 s so routing does not hit the DB per call.
func (s *Service) snapshot(ctx context.Context) ([]Node, map[string]Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.loadedAt) < 2*time.Second && s.policies != nil {
		return s.nodes, s.policies, nil
	}
	n, err := s.loadNodes(ctx)
	if err != nil {
		return nil, nil, err
	}
	p, err := s.loadPolicies(ctx)
	if err != nil {
		return nil, nil, err
	}
	s.nodes, s.policies, s.loadedAt = n, p, time.Now()
	return n, p, nil
}

// Invalidate drops the cache after an admin change.
func (s *Service) Invalidate() {
	s.mu.Lock()
	s.loadedAt = time.Time{}
	s.mu.Unlock()
}

var ErrNoNode = errors.New("no healthy media node with free capacity")

// Route picks the nodes to try for a new call in a pool, falling back to the policy's fallback
// pool when the pool has no eligible node. It returns the pool actually used.
func (s *Service) Route(ctx context.Context, pool, tenantKey string) ([]Node, string, error) {
	nodes, pols, err := s.snapshot(ctx)
	if err != nil {
		return nil, "", err
	}
	tried := map[string]bool{}
	for p := pool; p != "" && !tried[p]; {
		tried[p] = true
		pol, ok := pols[p]
		if !ok {
			break
		}
		if out := s.Sel.Order(pol, nodes, tenantKey); len(out) > 0 {
			s.mu.Lock()
			s.routed[out[0].ID]++
			s.mu.Unlock()
			return out, p, nil
		}
		if pol.FallbackPool == nil {
			break
		}
		p = *pol.FallbackPool
	}
	return nil, pool, ErrNoNode
}

// ARIFor returns ARI credentials of a node (secret unsealed), for originating calls on it.
func (s *Service) ARIFor(n Node) (base, user, pass string) {
	if len(n.ariSecret) > 0 {
		pass, _ = s.D.Sealer.Open(n.ariSecret)
	}
	return n.ARIURL, n.ARIUser, pass
}

// FlushCounters persists how many calls were routed to each node (shown in the monitor).
func (s *Service) FlushCounters(ctx context.Context) error {
	s.mu.Lock()
	c := s.routed
	s.routed = map[string]int64{}
	s.mu.Unlock()
	for id, n := range c {
		if _, err := s.D.DB.Exec(ctx, `UPDATE media_nodes SET routed_total=routed_total+$2 WHERE id=$1`, id, n); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------- health monitor

type probe struct {
	ok       bool
	reason   string
	channels int
	version  string
	latency  time.Duration
}

// Check probes one node: ARI (version + live channel count) when configured, else a SIP OPTIONS ping.
func (s *Service) Check(ctx context.Context, n Node) probe {
	start := time.Now()
	if n.ARIURL != "" {
		base, user, pass := s.ARIFor(n)
		var info struct {
			System struct {
				Version string `json:"version"`
			} `json:"system"`
		}
		if err := s.ariGet(ctx, base, user, pass, "/ari/asterisk/info?only=system", &info); err != nil {
			return probe{reason: "ARI: " + err.Error(), latency: time.Since(start)}
		}
		var chans []json.RawMessage
		if err := s.ariGet(ctx, base, user, pass, "/ari/channels", &chans); err != nil {
			return probe{reason: "ARI channels: " + err.Error(), latency: time.Since(start)}
		}
		return probe{ok: true, reason: "ok", channels: len(chans), version: info.System.Version, latency: time.Since(start)}
	}
	if err := sipPing(ctx, n.SIPURI); err != nil {
		return probe{reason: "SIP OPTIONS: " + err.Error(), latency: time.Since(start)}
	}
	return probe{ok: true, reason: "ok (SIP only, no load data)", channels: n.ActiveChannels, latency: time.Since(start)}
}

func (s *Service) ariGet(ctx context.Context, base, user, pass, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(user, pass)
	res, err := s.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return errors.New("unreachable")
		}
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("http %d", res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// MarkDownAfter consecutive failed checks take a node out of rotation.
const MarkDownAfter = 2

// CheckAll probes every node that is not disabled and stores the result.
func (s *Service) CheckAll(ctx context.Context) error {
	nodes, err := s.loadNodes(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	changed := false
	var mu sync.Mutex
	for _, n := range nodes {
		if n.State == "disabled" {
			continue
		}
		wg.Add(1)
		go func(n Node) {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			p := s.Check(c, n)
			if s.record(ctx, n, p) {
				mu.Lock()
				changed = true
				mu.Unlock()
			}
		}(n)
	}
	wg.Wait()
	s.Invalidate()
	if changed {
		if err := s.SyncDispatcher(ctx); err != nil {
			slog.Warn("dispatcher sync", "err", err)
		}
	}
	return nil
}

// record stores a probe result; returns true when the node's healthy flag flipped.
func (s *Service) record(ctx context.Context, n Node, p probe) bool {
	fails := 0
	healthy := true
	if !p.ok {
		fails = n.FailCount + 1
		healthy = n.Healthy && fails < MarkDownAfter
	}
	_, err := s.D.DB.Exec(ctx, `UPDATE media_nodes SET healthy=$2, health_reason=$3, fail_count=$4, active_channels=$5,
		asterisk_version=CASE WHEN $6='' THEN asterisk_version ELSE $6 END, last_check_at=now(),
		last_ok_at=CASE WHEN $7 THEN now() ELSE last_ok_at END WHERE id=$1`,
		n.ID, healthy, p.reason, fails, p.channels, p.version, p.ok)
	if err != nil {
		slog.Error("node health", "node", n.Name, "err", err)
	}
	s.D.DB.Exec(ctx, `INSERT INTO node_metrics(node_id,channels,healthy,latency_ms) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
		n.ID, p.channels, healthy, int(p.latency.Milliseconds()))
	if healthy != n.Healthy {
		slog.Warn("media node health changed", "node", n.Name, "healthy", healthy, "reason", p.reason)
		s.D.DB.Exec(ctx, `INSERT INTO audit_log(action,target,detail) VALUES ('cluster.node.health',$1,jsonb_build_object('healthy',$2::boolean,'reason',$3::text))`,
			n.Name, healthy, p.reason)
		return true
	}
	return false
}

// Prune deletes metric samples older than 48 hours.
func (s *Service) Prune(ctx context.Context) error {
	_, err := s.D.DB.Exec(ctx, `DELETE FROM node_metrics WHERE at < now() - interval '48 hours'`)
	return err
}

// Run is the monitor loop: probe every 5 s, flush counters, prune hourly.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	last := time.Time{}
	for {
		if err := s.CheckAll(ctx); err != nil {
			slog.Error("cluster monitor", "err", err)
		}
		if err := s.FlushCounters(ctx); err != nil {
			slog.Error("cluster counters", "err", err)
		}
		if time.Since(last) > time.Hour {
			s.Prune(ctx)
			last = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ---------------------------------------------------------------- Kamailio dispatcher (fallback)

// DispatcherAlg maps a policy to the Kamailio dispatcher algorithm used when the routing API
// cannot be reached: 4 round-robin, 9 weight-based, 8 priority order. Least-loaded falls back
// to weight-based, because Kamailio alone does not see Asterisk channel counts.
var DispatcherAlg = map[string]int{"round_robin": 4, "least_loaded": 9, "weighted": 9, "priority_failover": 8}

// SyncDispatcher rewrites kamailio.dispatcher from the node registry (active, healthy nodes only)
// and asks Kamailio to reload.
func (s *Service) SyncDispatcher(ctx context.Context) error {
	nodes, err := s.loadNodes(ctx)
	if err != nil {
		return err
	}
	tx, err := s.D.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM kamailio.dispatcher WHERE setid BETWEEN 1 AND 4`); err != nil {
		return err
	}
	for _, n := range nodes {
		if n.State != "active" {
			continue
		}
		for _, p := range n.Pools {
			set, ok := DispatcherSet[p]
			if !ok {
				continue
			}
			// Kamailio's dispatcher priority is "higher first"; ours is "1 first".
			if _, err := tx.Exec(ctx, `INSERT INTO kamailio.dispatcher(setid,destination,flags,priority,attrs,description) VALUES ($1,$2,0,$3,$4,$5)`,
				set, n.SIPURI, 100-n.Priority, fmt.Sprintf("weight=%d;maxload=%d", n.Weight, n.MaxChannels), n.Name); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, u := range s.KamailioRPC {
		body := []byte(`{"jsonrpc":"2.0","method":"dispatcher.reload","id":1}`)
		req, _ := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if res, err := s.HTTP.Do(req); err != nil {
			slog.Warn("kamailio dispatcher.reload", "url", u, "err", err)
		} else {
			res.Body.Close()
		}
	}
	return nil
}

// ---------------------------------------------------------------- SIP OPTIONS ping

// sipPing sends one SIP OPTIONS over UDP and waits up to 2 s for any SIP response.
func sipPing(ctx context.Context, uri string) error {
	hostport := strings.TrimPrefix(strings.TrimPrefix(uri, "sips:"), "sip:")
	if i := strings.IndexAny(hostport, ";?"); i >= 0 {
		hostport = hostport[:i]
	}
	if _, _, err := net.SplitHostPort(hostport); err != nil {
		hostport = net.JoinHostPort(hostport, "5060")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", hostport)
	if err != nil {
		return err
	}
	defer conn.Close()
	local := conn.LocalAddr().String()
	branch := "z9hG4bK" + security.RandomToken(8)
	msg := "OPTIONS sip:" + hostport + " SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP " + local + ";branch=" + branch + ";rport\r\n" +
		"Max-Forwards: 70\r\n" +
		"From: <sip:monitor@racetalk.invalid>;tag=" + security.RandomToken(6) + "\r\n" +
		"To: <sip:" + hostport + ">\r\n" +
		"Call-ID: " + security.RandomToken(12) + "@racetalk\r\n" +
		"CSeq: 1 OPTIONS\r\n" +
		"User-Agent: raceTalk-monitor\r\n" +
		"Content-Length: 0\r\n\r\n"
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte(msg)); err != nil {
		return err
	}
	buf := make([]byte, 2048)
	n, err := conn.Read(buf)
	if err != nil {
		return errors.New("no reply")
	}
	if !bytes.HasPrefix(buf[:n], []byte("SIP/2.0 ")) {
		return errors.New("not a SIP reply")
	}
	return nil
}
