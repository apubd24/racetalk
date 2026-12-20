// Package voiceblast owns contact lists, DNC, campaigns and the campaign dialer loop.
package voiceblast

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/events"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/pbx"
)

func CreateList(ctx context.Context, q db.Querier, tenantID, name string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `INSERT INTO contact_lists(tenant_id,name) VALUES ($1,$2)
		ON CONFLICT (tenant_id,name) DO UPDATE SET name=EXCLUDED.name RETURNING id`, tenantID, name).Scan(&id)
	return id, err
}

type Contact struct {
	Phone    string            `json:"phone"`
	Name     string            `json:"name,omitempty"`
	Vars     map[string]string `json:"vars,omitempty"`
	Verified bool              `json:"-"`
}

// AddContacts normalises and inserts contacts; duplicates are skipped. Returns inserted count.
func AddContacts(ctx context.Context, q db.Querier, tenantID, listID string, cs []Contact) (int, error) {
	n := 0
	for _, c := range cs {
		p := billing.NormalizeBD(c.Phone)
		if len(p) < 8 || len(p) > 15 {
			continue
		}
		vars, _ := json.Marshal(c.Vars)
		if c.Vars == nil {
			vars = []byte("{}")
		}
		tag, err := q.Exec(ctx, `INSERT INTO contacts(list_id,tenant_id,phone,name,vars,verified) VALUES ($1,$2,$3,NULLIF($4,''),$5,$6)
			ON CONFLICT (list_id,phone) DO NOTHING`, listID, tenantID, p, c.Name, vars, c.Verified)
		if err != nil {
			return n, err
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

type Campaign struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Type        string          `json:"type"`
	Status      string          `json:"status"`
	ListID      *string         `json:"list_id"`
	FlowID      *string         `json:"flow_id,omitempty"`
	Message     json.RawMessage `json:"message"`
	CallerID    *string         `json:"caller_id"`
	MaxRetries  int             `json:"max_retries"`
	CPS         int             `json:"cps"`
	MaxConc     int             `json:"max_concurrent"`
	BudgetMinor *int64          `json:"budget_minor"`
	ScheduleAt  *time.Time      `json:"schedule_at"`
	Stats       *Stats          `json:"stats,omitempty"`
}

type Stats struct {
	Contacts  int `json:"contacts"`
	Attempted int `json:"attempted"`
	Answered  int `json:"answered"`
	Failed    int `json:"failed"`
	Pending   int `json:"pending"`
}

type NewCampaign struct {
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	ListID     *string        `json:"list_id"`
	FlowID     *string        `json:"flow_id"`
	Message    map[string]any `json:"message"`
	CallerID   *string        `json:"caller_id"`
	MaxRetries int            `json:"max_retries"`
	CPS        int            `json:"cps"`
	MaxConc    int            `json:"max_concurrent"`
	Budget     *int64         `json:"budget_minor"`
	ScheduleAt *time.Time     `json:"schedule_at"`
}

func CreateCampaign(ctx context.Context, tx pgx.Tx, tenantID string, c NewCampaign) (string, error) {
	if err := pbx.CheckLimit(ctx, tx, tenantID, "campaigns"); err != nil {
		return "", err
	}
	if c.Type == "" {
		c.Type = "broadcast"
	}
	c.CPS = min(max(c.CPS, 1), 100)
	c.MaxConc = max(c.MaxConc, 1)
	msg, _ := json.Marshal(c.Message)
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO campaigns(tenant_id,name,type,list_id,flow_id,message,caller_id,max_retries,cps,max_concurrent,budget_minor,schedule_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING id`,
		tenantID, c.Name, c.Type, c.ListID, c.FlowID, msg, c.CallerID, c.MaxRetries, c.CPS, c.MaxConc, c.Budget, c.ScheduleAt).Scan(&id)
	if err != nil {
		return "", httpx.BadRequest("could not create campaign: " + err.Error())
	}
	return id, nil
}

// ---------------------------------------------------------------- dialer

// Originator places one outbound call (ARI in production, log in dev). It must not block for the call duration.
type Originator interface {
	Originate(ctx context.Context, req CallRequest) (callID string, err error)
}

type CallRequest struct {
	TenantID   string
	CampaignID string
	ContactID  string
	To         string
	CallerID   string
	Message    json.RawMessage
	FlowID     *string
	Attempt    int
	MaxSeconds int64
}

type LogOriginator struct{}

func (LogOriginator) Originate(_ context.Context, r CallRequest) (string, error) {
	id := fmt.Sprintf("dev-%s-%d", r.ContactID[:8], r.Attempt)
	slog.Info("originate (log driver, no real call)", "campaign", r.CampaignID, "attempt", r.Attempt)
	return id, nil
}

// Dialer runs campaigns: one tick places up to CPS calls per running campaign within calling hours,
// skipping DNC, unverified contacts for restricted tenants, and stopping at budget.
type Dialer struct {
	D    *app.Deps
	Orig Originator
}

func (d *Dialer) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := d.Tick(ctx, time.Now()); err != nil {
				slog.Error("dialer tick", "err", err)
			}
		}
	}
}

func (d *Dialer) Tick(ctx context.Context, now time.Time) error {
	// scheduled -> running
	if _, err := d.D.DB.Exec(ctx, `UPDATE campaigns SET status='running', updated_at=now() WHERE status='scheduled' AND schedule_at <= $1`, now); err != nil {
		return err
	}
	rows, err := d.D.DB.Query(ctx, `SELECT c.id, c.tenant_id, t.status, c.cps, c.max_concurrent, c.max_retries, c.retry_minutes,
		COALESCE(c.caller_id,''), c.message, c.flow_id, c.calling_hours, c.budget_minor
		FROM campaigns c JOIN tenants t ON t.id=c.tenant_id WHERE c.status='running'`)
	if err != nil {
		return err
	}
	type camp struct {
		id, tenant, tstatus, callerID string
		cps, conc, retries, retryMin  int
		msg, hours                    []byte
		flowID                        *string
		budget                        *int64
	}
	var cs []camp
	for rows.Next() {
		var c camp
		if err := rows.Scan(&c.id, &c.tenant, &c.tstatus, &c.cps, &c.conc, &c.retries, &c.retryMin, &c.callerID, &c.msg, &c.flowID, &c.hours, &c.budget); err != nil {
			rows.Close()
			return err
		}
		cs = append(cs, c)
	}
	rows.Close()
	for _, c := range cs {
		if c.tstatus == "suspended" || c.tstatus == "archived" {
			d.D.DB.Exec(ctx, `UPDATE campaigns SET status='paused' WHERE id=$1`, c.id)
			continue
		}
		var hrs struct{ Start, End string }
		json.Unmarshal(c.hours, &hrs)
		loc, _ := time.LoadLocation("Asia/Dhaka")
		if loc == nil {
			loc = time.FixedZone("BDT", 6*3600)
		}
		hm := now.In(loc).Format("15:04")
		if hrs.Start != "" && (hm < hrs.Start || hm >= hrs.End) {
			continue
		}
		if c.budget != nil {
			var spent int64
			d.D.DB.QueryRow(ctx, `SELECT COALESCE(sum(cost_minor),0) FROM cdrs WHERE call_id IN (SELECT call_id FROM campaign_attempts WHERE campaign_id=$1)`, c.id).Scan(&spent)
			if spent >= *c.budget {
				d.D.DB.Exec(ctx, `UPDATE campaigns SET status='paused', updated_at=now() WHERE id=$1`, c.id)
				events.Emit(ctx, d.D.DB, &c.tenant, "campaign.budget_reached", map[string]any{"campaign_id": c.id})
				continue
			}
		}
		var inflight int
		d.D.DB.QueryRow(ctx, `SELECT count(*) FROM campaign_attempts WHERE campaign_id=$1 AND status IN ('dialing','ringing','answered_live')`, c.id).Scan(&inflight)
		slots := min(c.cps, c.conc-inflight)
		if slots <= 0 {
			continue
		}
		// next contacts: never attempted, or failed with retries left and retry delay passed
		crow, err := d.D.DB.Query(ctx, `SELECT ct.id, ct.phone, COALESCE(max(a.attempt),0)
			FROM contacts ct
			LEFT JOIN campaign_attempts a ON a.campaign_id=$1 AND a.contact_id=ct.id
			WHERE ct.list_id=(SELECT list_id FROM campaigns WHERE id=$1)
			  AND NOT EXISTS (SELECT 1 FROM dnc_numbers dn WHERE dn.tenant_id=$2 AND dn.phone=ct.phone)
			  AND ($3 <> 'restricted' OR ct.verified)
			GROUP BY ct.id
			HAVING bool_and(a.status IS NULL OR a.status IN ('failed','no_answer','busy'))
			   AND COALESCE(max(a.attempt),0) <= $4
			   AND (max(a.created_at) IS NULL OR max(a.created_at) < $5)
			ORDER BY COALESCE(max(a.attempt),0), ct.id LIMIT $6`,
			c.id, c.tenant, c.tstatus, c.retries, now.Add(-time.Duration(c.retryMin)*time.Minute), slots)
		if err != nil {
			return err
		}
		type next struct {
			id, phone string
			attempt   int
		}
		var ns []next
		for crow.Next() {
			var n next
			crow.Scan(&n.id, &n.phone, &n.attempt)
			ns = append(ns, n)
		}
		crow.Close()
		if len(ns) == 0 && inflight == 0 {
			d.D.DB.Exec(ctx, `UPDATE campaigns SET status='completed', updated_at=now() WHERE id=$1`, c.id)
			events.Emit(ctx, d.D.DB, &c.tenant, "campaign.completed", map[string]any{"campaign_id": c.id})
			continue
		}
		for _, n := range ns {
			auth, err := billing.Authorize(ctx, d.D.DB, c.tenant, n.phone)
			if err != nil {
				return err
			}
			if !auth.Allowed {
				if auth.Reason == "insufficient_balance" {
					d.D.DB.Exec(ctx, `UPDATE campaigns SET status='paused', updated_at=now() WHERE id=$1`, c.id)
					events.Emit(ctx, d.D.DB, &c.tenant, "campaign.paused_low_balance", map[string]any{"campaign_id": c.id})
					break
				}
				d.D.DB.Exec(ctx, `INSERT INTO campaign_attempts(campaign_id,contact_id,attempt,status) VALUES ($1,$2,$3,'blocked') ON CONFLICT DO NOTHING`,
					c.id, n.id, n.attempt+1)
				continue
			}
			tag, err := d.D.DB.Exec(ctx, `INSERT INTO campaign_attempts(campaign_id,contact_id,attempt,status) VALUES ($1,$2,$3,'dialing') ON CONFLICT DO NOTHING`,
				c.id, n.id, n.attempt+1)
			if err != nil || tag.RowsAffected() == 0 {
				continue
			}
			callID, err := d.Orig.Originate(ctx, CallRequest{TenantID: c.tenant, CampaignID: c.id, ContactID: n.id, To: n.phone,
				CallerID: c.callerID, Message: c.msg, FlowID: c.flowID, Attempt: n.attempt + 1, MaxSeconds: auth.MaxSeconds})
			status := "dialing"
			if err != nil {
				status = "failed"
			}
			d.D.DB.Exec(ctx, `UPDATE campaign_attempts SET call_id=NULLIF($4,''), status=$5 WHERE campaign_id=$1 AND contact_id=$2 AND attempt=$3`,
				c.id, n.id, n.attempt+1, callID, status)
		}
	}
	return nil
}

// AttemptResult records the outcome of a campaign call (posted by the media controller).
func AttemptResult(ctx context.Context, q db.Querier, callID, status, dtmf string) error {
	_, err := q.Exec(ctx, `UPDATE campaign_attempts SET status=$2, dtmf=NULLIF($3,'') WHERE call_id=$1`, callID, status, dtmf)
	return err
}

// ---------------------------------------------------------------- HTTP

type Handler struct {
	D      *app.Deps
	Dialer *Dialer
}

func (h *Handler) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/v1/campaigns", wrap(httpx.H(h.list)))
	mux.Handle("POST /api/v1/campaigns", wrap(httpx.H(h.create)))
	mux.Handle("GET /api/v1/campaigns/{id}", wrap(httpx.H(h.get)))
	mux.Handle("POST /api/v1/campaigns/{id}/{action}", wrap(httpx.H(h.action)))
	mux.Handle("GET /api/v1/contact-lists", wrap(httpx.H(h.lists)))
	mux.Handle("POST /api/v1/contact-lists", wrap(httpx.H(h.createList)))
	mux.Handle("POST /api/v1/contact-lists/{id}/contacts", wrap(httpx.H(h.upload)))
	mux.Handle("POST /api/v1/dnc", wrap(httpx.H(h.addDNC)))
}

func stats(ctx context.Context, q db.Querier, id string) *Stats {
	s := &Stats{}
	q.QueryRow(ctx, `SELECT (SELECT count(*) FROM contacts WHERE list_id=c.list_id),
		count(DISTINCT a.contact_id), count(DISTINCT a.contact_id) FILTER (WHERE a.status IN ('answered','answered_live','completed')),
		count(DISTINCT a.contact_id) FILTER (WHERE a.status IN ('failed','blocked','no_answer','busy'))
		FROM campaigns c LEFT JOIN campaign_attempts a ON a.campaign_id=c.id WHERE c.id=$1 GROUP BY c.list_id`, id).
		Scan(&s.Contacts, &s.Attempted, &s.Answered, &s.Failed)
	s.Pending = max(s.Contacts-s.Attempted, 0)
	return s
}

const campCols = `id,name,type,status,list_id,flow_id,message,caller_id,max_retries,cps,max_concurrent,budget_minor,schedule_at`

func scanCamp(row pgx.Row) (*Campaign, error) {
	var c Campaign
	err := row.Scan(&c.ID, &c.Name, &c.Type, &c.Status, &c.ListID, &c.FlowID, &c.Message, &c.CallerID, &c.MaxRetries, &c.CPS, &c.MaxConc, &c.BudgetMinor, &c.ScheduleAt)
	return &c, err
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT `+campCols+` FROM campaigns WHERE tenant_id=$1 ORDER BY created_at DESC`, t)
	if err != nil {
		return err
	}
	out := []*Campaign{}
	for rows.Next() {
		c, err := scanCamp(rows)
		if err != nil {
			rows.Close()
			return err
		}
		out = append(out, c)
	}
	rows.Close()
	for _, c := range out {
		c.Stats = stats(r.Context(), h.D.DB, c.ID)
	}
	httpx.JSON(w, 200, map[string]any{"campaigns": out})
	return nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	c, err := scanCamp(h.D.DB.QueryRow(r.Context(), `SELECT `+campCols+` FROM campaigns WHERE id=$1 AND tenant_id=$2`, r.PathValue("id"), t))
	if err != nil {
		return httpx.ErrNotFound
	}
	c.Stats = stats(r.Context(), h.D.DB, c.ID)
	httpx.JSON(w, 200, c)
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin", "supervisor"); err != nil {
		return err
	}
	if err := httpx.RequireScope(r, "campaigns:write"); err != nil {
		return err
	}
	var in NewCampaign
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var id string
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		if in.ListID != nil {
			var ok bool
			tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM contact_lists WHERE id=$1 AND tenant_id=$2)`, *in.ListID, t).Scan(&ok)
			if !ok {
				return httpx.BadRequest("unknown contact list")
			}
		}
		var err error
		id, err = CreateCampaign(r.Context(), tx, t, in)
		return err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

// action: start | pause | cancel | test. "test" calls only the tenant's verified contacts in the list, once.
func (h *Handler) action(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin", "supervisor"); err != nil {
		return err
	}
	id := r.PathValue("id")
	var from []string
	var to string
	switch r.PathValue("action") {
	case "start":
		from, to = []string{"draft", "paused", "scheduled"}, "running"
	case "pause":
		from, to = []string{"running", "scheduled"}, "paused"
	case "cancel":
		from, to = []string{"draft", "running", "paused", "scheduled"}, "cancelled"
	case "test":
		return h.test(w, r, t, id)
	default:
		return httpx.ErrNotFound
	}
	if to == "running" {
		var listID *string
		var n int
		h.D.DB.QueryRow(r.Context(), `SELECT list_id, (SELECT count(*) FROM contacts WHERE list_id=c.list_id) FROM campaigns c WHERE id=$1 AND tenant_id=$2`, id, t).Scan(&listID, &n)
		if listID == nil || n == 0 {
			return httpx.Unprocessable("no_contacts", "add contacts before starting")
		}
	}
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE campaigns SET status=$3, updated_at=now() WHERE id=$1 AND tenant_id=$2 AND status = ANY($4)`, id, t, to, from)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.Conflict("campaign cannot move to " + to + " from its current state")
	}
	events.Emit(r.Context(), h.D.DB, &t, "campaign."+to, map[string]any{"campaign_id": id})
	httpx.JSON(w, 200, map[string]any{"status": to})
	return nil
}

func (h *Handler) test(w http.ResponseWriter, r *http.Request, t, id string) error {
	rows, err := h.D.DB.Query(r.Context(), `SELECT ct.id, ct.phone, c.message, COALESCE(c.caller_id,'') FROM campaigns c
		JOIN contacts ct ON ct.list_id=c.list_id AND ct.verified WHERE c.id=$1 AND c.tenant_id=$2 LIMIT 3`, id, t)
	if err != nil {
		return err
	}
	type tc struct {
		id, phone, cid string
		msg            []byte
	}
	var ts []tc
	for rows.Next() {
		var x tc
		rows.Scan(&x.id, &x.phone, &x.msg, &x.cid)
		ts = append(ts, x)
	}
	rows.Close()
	if len(ts) == 0 {
		return httpx.Unprocessable("no_verified_contacts", "the test call goes only to verified numbers in the list")
	}
	var calls []string
	for _, x := range ts {
		auth, _ := billing.Authorize(r.Context(), h.D.DB, t, x.phone)
		if auth == nil || !auth.Allowed {
			return httpx.PaymentRequired("not_authorized", "call not allowed: top up or check your plan")
		}
		cid, err := h.Dialer.Orig.Originate(r.Context(), CallRequest{TenantID: t, CampaignID: id, ContactID: x.id, To: x.phone, CallerID: x.cid,
			Message: x.msg, Attempt: 0, MaxSeconds: min(auth.MaxSeconds, 120)})
		if err != nil {
			return err
		}
		calls = append(calls, cid)
	}
	httpx.JSON(w, 200, map[string]any{"test_calls": calls})
	return nil
}

func (h *Handler) lists(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT l.id,l.name,count(c.id) FROM contact_lists l LEFT JOIN contacts c ON c.list_id=l.id
		WHERE l.tenant_id=$1 GROUP BY l.id ORDER BY l.name`, t)
	if err != nil {
		return err
	}
	type L struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Count int    `json:"contacts"`
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (L, error) {
		var l L
		err := r.Scan(&l.ID, &l.Name, &l.Count)
		return l, err
	})
	if out == nil {
		out = []L{}
	}
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"lists": out})
	return nil
}

func (h *Handler) createList(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	id, err := CreateList(r.Context(), h.D.DB, t, in.Name)
	if err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

// upload accepts JSON {"contacts":[...]} or text/csv with header phone,name.
func (h *Handler) upload(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var ok bool
	h.D.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM contact_lists WHERE id=$1 AND tenant_id=$2)`, r.PathValue("id"), t).Scan(&ok)
	if !ok {
		return httpx.ErrNotFound
	}
	var cs []Contact
	if strings.HasPrefix(r.Header.Get("Content-Type"), "text/csv") {
		rd := csv.NewReader(io.LimitReader(r.Body, 20<<20))
		head, err := rd.Read()
		if err != nil {
			return httpx.BadRequest("empty CSV")
		}
		idx := map[string]int{}
		for i, c := range head {
			idx[strings.ToLower(strings.TrimSpace(c))] = i
		}
		pi, ok := idx["phone"]
		if !ok {
			return httpx.BadRequest("CSV needs a phone column")
		}
		for {
			rec, err := rd.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				return httpx.BadRequest("bad CSV: " + err.Error())
			}
			c := Contact{Phone: rec[pi], Vars: map[string]string{}}
			for k, i := range idx {
				if k == "name" && i < len(rec) {
					c.Name = rec[i]
				} else if k != "phone" && i < len(rec) {
					c.Vars[k] = rec[i]
				}
			}
			cs = append(cs, c)
		}
	} else {
		var in struct {
			Contacts []Contact `json:"contacts"`
		}
		if err := httpx.Decode(r, &in); err != nil {
			return err
		}
		cs = in.Contacts
	}
	var limit int
	if plan, err := billing.PlanOf(r.Context(), h.D.DB, t); err == nil {
		limit = plan.Limit("campaign_contacts")
	}
	if limit > 0 {
		var have int
		h.D.DB.QueryRow(r.Context(), `SELECT count(*) FROM contacts WHERE tenant_id=$1`, t).Scan(&have)
		if have+len(cs) > limit {
			return httpx.PaymentRequired("limit_reached", fmt.Sprintf("your package allows %d contacts", limit))
		}
	}
	n, err := AddContacts(r.Context(), h.D.DB, t, r.PathValue("id"), cs)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"added": n, "received": len(cs)})
	return nil
}

func (h *Handler) addDNC(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var in struct {
		Phones []string `json:"phones"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	for _, p := range in.Phones {
		h.D.DB.Exec(r.Context(), `INSERT INTO dnc_numbers(tenant_id,phone) VALUES ($1,$2) ON CONFLICT DO NOTHING`, t, billing.NormalizeBD(p))
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}
