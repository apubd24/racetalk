// Package account serves the signed-in user's view (me, dashboard, onboarding) and the Super Admin console APIs.
package account

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/httpx"
)

type Handler struct {
	D    *app.Deps
	Kick func()
}

func (h *Handler) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler, admin func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/v1/me", wrap(httpx.H(h.me)))
	mux.Handle("GET /api/v1/dashboard", wrap(httpx.H(h.dashboard)))
	mux.Handle("POST /api/v1/onboarding/{code}/done", wrap(httpx.H(h.taskDone)))

	mux.Handle("GET /admin/v1/stats", admin(httpx.H(h.stats)))
	mux.Handle("GET /admin/v1/tenants", admin(httpx.H(h.tenants)))
	mux.Handle("POST /admin/v1/tenants/{id}/status", admin(httpx.H(h.setTenantStatus)))
	mux.Handle("GET /admin/v1/signups", admin(httpx.H(h.signups)))
	mux.Handle("POST /admin/v1/signups/{id}/approve", admin(httpx.H(h.approve)))
	mux.Handle("POST /admin/v1/signups/{id}/retry", admin(httpx.H(h.retry)))
	mux.Handle("GET /admin/v1/funnel", admin(httpx.H(h.funnel)))
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) error {
	p := httpx.PrincipalFrom(r.Context())
	out := map[string]any{"user_id": p.UserID, "role": p.Role, "name": p.Name, "tenant_id": p.TenantID}
	if p.TenantID != "" {
		var slug, name, status, mode string
		h.D.DB.QueryRow(r.Context(), `SELECT slug,name,status,billing_mode FROM tenants WHERE id=$1`, p.TenantID).Scan(&slug, &name, &status, &mode)
		out["tenant"] = map[string]any{"slug": slug, "name": name, "status": status, "billing_mode": mode}
		var extID *string
		h.D.DB.QueryRow(r.Context(), `SELECT a.extension_id::text FROM agents a WHERE a.user_id=$1`, p.UserID).Scan(&extID)
		out["agent_extension_id"] = extID
	}
	httpx.JSON(w, 200, out)
	return nil
}

func (h *Handler) dashboard(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	d := map[string]any{}
	var ext, agents, queues, ivrs, camps, ai, nums int
	h.D.DB.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM extensions WHERE tenant_id=$1 AND status='active'),
		(SELECT count(*) FROM agents WHERE tenant_id=$1),
		(SELECT count(*) FROM queues WHERE tenant_id=$1),
		(SELECT count(*) FROM flows WHERE tenant_id=$1 AND kind='ivr'),
		(SELECT count(*) FROM campaigns WHERE tenant_id=$1),
		(SELECT count(*) FROM ai_agents WHERE tenant_id=$1),
		(SELECT count(*) FROM dids WHERE tenant_id=$1)`, t).Scan(&ext, &agents, &queues, &ivrs, &camps, &ai, &nums)
	d["counts"] = map[string]int{"extensions": ext, "agents": agents, "queues": queues, "ivrs": ivrs, "campaigns": camps, "ai_agents": ai, "numbers": nums}
	var calls, answered, mins int
	var spend int64
	h.D.DB.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE billsec>0), COALESCE(sum(billsec),0)/60, COALESCE(sum(cost_minor),0)
		FROM cdrs WHERE tenant_id=$1 AND started_at > now()-interval '30 days'`, t).Scan(&calls, &answered, &mins, &spend)
	d["last_30_days"] = map[string]any{"calls": calls, "answered": answered, "minutes": mins, "spend_minor": spend}
	rows, err := h.D.DB.Query(ctx, `SELECT date_trunc('day', started_at)::date, count(*), COALESCE(sum(billsec),0)/60 FROM cdrs
		WHERE tenant_id=$1 AND started_at > now()-interval '14 days' GROUP BY 1 ORDER BY 1`, t)
	if err == nil {
		type day struct {
			Day     time.Time `json:"day"`
			Calls   int       `json:"calls"`
			Minutes int       `json:"minutes"`
		}
		days, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (day, error) {
			var x day
			err := r.Scan(&x.Day, &x.Calls, &x.Minutes)
			return x, err
		})
		if days == nil {
			days = []day{}
		}
		d["daily"] = days
	}
	rows, err = h.D.DB.Query(ctx, `SELECT code,title,done_at IS NOT NULL FROM onboarding_tasks WHERE tenant_id=$1 ORDER BY sort`, t)
	if err == nil {
		type task struct {
			Code  string `json:"code"`
			Title string `json:"title"`
			Done  bool   `json:"done"`
		}
		ts, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (task, error) {
			var x task
			err := r.Scan(&x.Code, &x.Title, &x.Done)
			return x, err
		})
		if ts == nil {
			ts = []task{}
		}
		d["onboarding"] = ts
	}
	httpx.JSON(w, 200, d)
	return nil
}

func (h *Handler) taskDone(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	h.D.DB.Exec(r.Context(), `UPDATE onboarding_tasks SET done_at=COALESCE(done_at,now()) WHERE tenant_id=$1 AND code=$2`, t, r.PathValue("code"))
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// ---------------------------------------------------------------- Super Admin

func (h *Handler) stats(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{}
	var tenants, active, trial, signups24, calls24 int
	var revenue30 int64
	h.D.DB.QueryRow(r.Context(), `SELECT (SELECT count(*) FROM tenants WHERE status<>'archived'),
		(SELECT count(*) FROM tenants WHERE status='active'),
		(SELECT count(*) FROM subscriptions WHERE status='trialing'),
		(SELECT count(*) FROM signup_requests WHERE created_at > now()-interval '1 day'),
		(SELECT count(*) FROM cdrs WHERE started_at > now()-interval '1 day'),
		(SELECT COALESCE(sum(amount_minor),0) FROM payments WHERE status='succeeded' AND created_at > now()-interval '30 days')`).
		Scan(&tenants, &active, &trial, &signups24, &calls24, &revenue30)
	out["tenants"], out["active_tenants"], out["trials"], out["signups_24h"], out["calls_24h"], out["revenue_30d_minor"] = tenants, active, trial, signups24, calls24, revenue30
	httpx.JSON(w, 200, out)
	return nil
}

func (h *Handler) tenants(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.D.DB.Query(r.Context(), `SELECT t.id,t.slug,t.name,t.status,t.billing_mode,COALESCE(p.code,''),COALESCE(w.balance_minor,0),t.created_at,
		COALESCE(k.id::text,''),COALESCE(k.name,''),t.acquisition_channel
		FROM tenants t LEFT JOIN wallets w ON w.tenant_id=t.id LEFT JOIN kams k ON k.id=t.kam_id
		LEFT JOIN subscriptions s ON s.tenant_id=t.id AND s.status IN ('trialing','active','past_due')
		LEFT JOIN package_versions v ON v.id=s.package_version_id LEFT JOIN packages p ON p.id=v.package_id
		ORDER BY t.created_at DESC LIMIT 500`)
	if err != nil {
		return err
	}
	type T struct {
		ID, Slug, Name, Status, Mode, Package string
		KAMID, KAM, Channel                   string
		Balance                               int64
		Created                               time.Time
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (map[string]any, error) {
		var x T
		err := r.Scan(&x.ID, &x.Slug, &x.Name, &x.Status, &x.Mode, &x.Package, &x.Balance, &x.Created, &x.KAMID, &x.KAM, &x.Channel)
		return map[string]any{"kam_id": x.KAMID, "kam": x.KAM, "acquisition_channel": x.Channel, "id": x.ID, "slug": x.Slug, "name": x.Name, "status": x.Status, "billing_mode": x.Mode, "package": x.Package,
			"balance_minor": x.Balance, "created_at": x.Created}, err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"tenants": out})
	return nil
}

func (h *Handler) setTenantStatus(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Status string `json:"status"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if in.Status != "active" && in.Status != "suspended" && in.Status != "restricted" {
		return httpx.BadRequest("status must be active, suspended or restricted")
	}
	p := httpx.PrincipalFrom(r.Context())
	if _, err := h.D.DB.Exec(r.Context(), `UPDATE tenants SET status=$2, updated_at=now() WHERE id=$1`, r.PathValue("id"), in.Status); err != nil {
		return err
	}
	h.D.DB.Exec(r.Context(), `INSERT INTO audit_log(tenant_id,actor_id,action,detail) VALUES ($1,$2,'tenant.status',jsonb_build_object('status',$3::text))`,
		r.PathValue("id"), p.UserID, in.Status)
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) signups(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.D.DB.Query(r.Context(), `SELECT s.id,s.status,s.company_name,s.slug,s.email,p.code,s.risk_score,s.failure_reason,s.created_at
		FROM signup_requests s JOIN package_versions v ON v.id=s.package_version_id JOIN packages p ON p.id=v.package_id
		WHERE ($1='' OR s.status=$1) ORDER BY s.created_at DESC LIMIT 300`, r.URL.Query().Get("status"))
	if err != nil {
		return err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (map[string]any, error) {
		var id, st, co, slug, email, pkg string
		var risk int
		var fail *string
		var at time.Time
		err := r.Scan(&id, &st, &co, &slug, &email, &pkg, &risk, &fail, &at)
		return map[string]any{"id": id, "status": st, "company": co, "slug": slug, "email": email, "package": pkg, "risk": risk, "failure_reason": fail, "created_at": at}, err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"signups": out})
	return nil
}

// approve moves a reviewed trial (kyc_pending) into provisioning.
func (h *Handler) approve(w http.ResponseWriter, r *http.Request) error {
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE signup_requests SET status='trial', updated_at=now() WHERE id=$1 AND status='kyc_pending'`, r.PathValue("id"))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.Conflict("signup is not waiting for review")
	}
	if h.Kick != nil {
		h.Kick()
	}
	httpx.JSON(w, 200, map[string]any{"status": "trial"})
	return nil
}

// retry re-runs a failed provisioning after the cause is fixed.
func (h *Handler) retry(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE signup_requests SET status='provisioning', failure_reason=NULL, tenant_id=NULL, updated_at=now()
		WHERE id=$1 AND status='provisioning_failed'`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.Conflict("signup is not in provisioning_failed")
	}
	// archived half-built tenant keeps its slug; free it for the retry
	h.D.DB.Exec(r.Context(), `UPDATE tenants SET slug=slug||'-x'||substr(md5(random()::text),1,4) WHERE status='archived' AND slug=(SELECT slug FROM signup_requests WHERE id=$1)`, id)
	h.D.DB.Exec(r.Context(), `UPDATE dids SET status='held', held_by_signup=$1, hold_expires_at=now()+interval '1 day'
		WHERE id=(SELECT did_id FROM signup_requests WHERE id=$1) AND status='available'`, id)
	h.D.DB.Exec(r.Context(), `DELETE FROM provisioning_steps WHERE signup_id=$1`, id)
	if h.Kick != nil {
		h.Kick()
	}
	httpx.JSON(w, 200, map[string]any{"status": "provisioning"})
	return nil
}

// funnel: visit is measured by the website; here signup -> verified -> paid/trial -> active -> first call.
func (h *Handler) funnel(w http.ResponseWriter, r *http.Request) error {
	var started, otp, email, paid, active, firstCall int
	h.D.DB.QueryRow(r.Context(), `SELECT count(*),
		count(*) FILTER (WHERE mobile_verified_at IS NOT NULL),
		count(*) FILTER (WHERE email_verified_at IS NOT NULL),
		count(*) FILTER (WHERE status IN ('paid','trial','provisioning','provisioned','active')),
		count(*) FILTER (WHERE status='active'),
		count(*) FILTER (WHERE tenant_id IN (SELECT DISTINCT tenant_id FROM cdrs))
		FROM signup_requests WHERE created_at > now()-interval '30 days'`).Scan(&started, &otp, &email, &paid, &active, &firstCall)
	httpx.JSON(w, 200, map[string]any{"started": started, "mobile_verified": otp, "email_verified": email, "paid_or_trial": paid, "active": active, "first_call": firstCall})
	return nil
}
