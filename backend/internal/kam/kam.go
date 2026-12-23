// Package kam manages key account managers (KAM), the customers each one owns, and the KAM-wise
// sales report. Website self-signups are assigned to the default web KAM ("Digital Marketing")
// by provisioning; the sales team can reassign a customer at any time (kept in kam_assignments).
package kam

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/httpx"
)

type Handler struct{ D *app.Deps }

func (h *Handler) Routes(mux *http.ServeMux, admin func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /admin/v1/kams", admin(httpx.H(h.list)))
	mux.Handle("POST /admin/v1/kams", admin(httpx.H(h.create)))
	mux.Handle("PATCH /admin/v1/kams/{id}", admin(httpx.H(h.update)))
	mux.Handle("POST /admin/v1/tenants/{id}/kam", admin(httpx.H(h.assign)))
	mux.Handle("GET /admin/v1/reports/kam-sales", admin(httpx.H(h.report)))
	mux.Handle("GET /admin/v1/reports/kam-sales/{id}/customers", admin(httpx.H(h.customers)))
}

var teams = map[string]bool{"sales": true, "digital_marketing": true, "partner": true, "enterprise": true}

type kamIn struct {
	Name         *string `json:"name"`
	Team         *string `json:"team"`
	Email        *string `json:"email"`
	Phone        *string `json:"phone"`
	IsDefaultWeb *bool   `json:"is_default_web"`
	Active       *bool   `json:"active"`
}

func (h *Handler) actor(r *http.Request) *string {
	if p := httpx.PrincipalFrom(r.Context()); p != nil && p.UserID != "" {
		return &p.UserID
	}
	return nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.D.DB.Query(r.Context(), `SELECT k.id::text, k.name, k.team, k.email, k.phone, k.is_default_web, k.active,
		(SELECT count(*) FROM tenants t WHERE t.kam_id=k.id AND t.status<>'archived') FROM kams k ORDER BY k.active DESC, k.name`)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, team, email, phone string
		var def, active bool
		var n int
		if err := rows.Scan(&id, &name, &team, &email, &phone, &def, &active, &n); err != nil {
			return err
		}
		out = append(out, map[string]any{"id": id, "name": name, "team": team, "email": email, "phone": phone,
			"is_default_web": def, "active": active, "customers": n})
	}
	httpx.JSON(w, 200, map[string]any{"kams": out})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var in kamIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if in.Name == nil || strings.TrimSpace(*in.Name) == "" {
		return httpx.BadRequest("name is required")
	}
	team := "sales"
	if in.Team != nil {
		team = *in.Team
	}
	if !teams[team] {
		return httpx.BadRequest("team must be sales, digital_marketing, partner or enterprise")
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return strings.TrimSpace(*p)
	}
	var id string
	err := h.D.DB.QueryRow(r.Context(), `INSERT INTO kams(name,team,email,phone) VALUES ($1,$2,$3,$4) RETURNING id`,
		strings.TrimSpace(*in.Name), team, str(in.Email), str(in.Phone)).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "unique") {
			return httpx.Conflict("a KAM with this name exists")
		}
		return err
	}
	h.D.DB.Exec(r.Context(), `INSERT INTO audit_log(actor_id,action,target) VALUES ($1,'kam.create',$2)`, h.actor(r), *in.Name)
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var in kamIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if in.Team != nil && !teams[*in.Team] {
		return httpx.BadRequest("unknown team")
	}
	ctx := r.Context()
	tx, err := h.D.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if in.IsDefaultWeb != nil && *in.IsDefaultWeb {
		// exactly one KAM receives website signups
		if _, err := tx.Exec(ctx, `UPDATE kams SET is_default_web=false WHERE is_default_web AND id::text<>$1`, r.PathValue("id")); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE kams SET name=coalesce($2,name), team=coalesce($3,team), email=coalesce($4,email), phone=coalesce($5,phone),
		is_default_web=coalesce($6,is_default_web), active=coalesce($7,active) WHERE id::text=$1`,
		r.PathValue("id"), in.Name, in.Team, in.Email, in.Phone, in.IsDefaultWeb, in.Active)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	h.D.DB.Exec(ctx, `INSERT INTO audit_log(actor_id,action,target) VALUES ($1,'kam.update',$2)`, h.actor(r), r.PathValue("id"))
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) assign(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		KAMID   string `json:"kam_id"`
		Channel string `json:"acquisition_channel"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	var active bool
	if err := h.D.DB.QueryRow(ctx, `SELECT active FROM kams WHERE id::text=$1`, in.KAMID).Scan(&active); err != nil || !active {
		return httpx.BadRequest("choose an active KAM")
	}
	if in.Channel != "" && in.Channel != "website" && in.Channel != "sales" && in.Channel != "partner" && in.Channel != "migration" {
		return httpx.BadRequest("unknown acquisition channel")
	}
	tag, err := h.D.DB.Exec(ctx, `UPDATE tenants SET kam_id=$2, acquisition_channel=CASE WHEN $3='' THEN acquisition_channel ELSE $3 END WHERE id::text=$1`,
		r.PathValue("id"), in.KAMID, in.Channel)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	h.D.DB.Exec(ctx, `INSERT INTO kam_assignments(tenant_id,kam_id,assigned_by) VALUES ($1,$2,$3)`, r.PathValue("id"), in.KAMID, h.actor(r))
	h.D.DB.Exec(ctx, `INSERT INTO audit_log(tenant_id,actor_id,action,target) VALUES ($1,$2,'tenant.kam',$3)`, r.PathValue("id"), h.actor(r), in.KAMID)
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func period(r *http.Request) (time.Time, time.Time, error) {
	q := r.URL.Query()
	now := time.Now()
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	to := now
	if v := q.Get("from"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			return from, to, httpx.BadRequest("from must be YYYY-MM-DD")
		}
		from = t
	}
	if v := q.Get("to"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			return from, to, httpx.BadRequest("to must be YYYY-MM-DD")
		}
		to = t.Add(24*time.Hour - time.Nanosecond)
	}
	if to.Before(from) || to.Sub(from) > 400*24*time.Hour {
		return from, to, httpx.BadRequest("period must be positive and at most 400 days")
	}
	return from, to, nil
}

type row struct {
	KAMID       string `json:"kam_id"`
	KAM         string `json:"kam"`
	Team        string `json:"team"`
	Customers   int    `json:"customers"`
	New         int    `json:"new_customers"`
	Active      int    `json:"active_customers"`
	Prepaid     int    `json:"prepaid"`
	Postpaid    int    `json:"postpaid"`
	Unlimited   int    `json:"unlimited"`
	Invoiced    int64  `json:"invoiced_minor"`
	Collected   int64  `json:"collected_minor"`
	Outstanding int64  `json:"outstanding_minor"`
	Minutes     int64  `json:"minutes"`
	UsageMinor  int64  `json:"usage_minor"`
}

// report: KAM-wise sales for a period (default: this month). Revenue is from invoices (VAT
// included), usage from rated CDRs. ?format=csv downloads it.
func (h *Handler) report(w http.ResponseWriter, r *http.Request) error {
	from, to, err := period(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `
		WITH t AS (SELECT id, kam_id, status, billing_mode, created_at FROM tenants WHERE status<>'archived'),
		inv AS (SELECT i.tenant_id, sum(i.total_minor) invoiced,
		               sum(i.total_minor) FILTER (WHERE i.status='paid') collected,
		               sum(i.total_minor) FILTER (WHERE i.status IN ('open','overdue')) outstanding
		        FROM invoices i WHERE i.created_at BETWEEN $1 AND $2 GROUP BY 1),
		use AS (SELECT c.tenant_id, sum(c.billsec)/60 minutes, sum(c.cost_minor) cost FROM cdrs c WHERE c.started_at BETWEEN $1 AND $2 GROUP BY 1)
		SELECT coalesce(k.id::text,''), coalesce(k.name,'(no KAM)'), coalesce(k.team,''),
		       count(t.id), count(t.id) FILTER (WHERE t.created_at BETWEEN $1 AND $2),
		       count(t.id) FILTER (WHERE t.status='active'),
		       count(t.id) FILTER (WHERE t.billing_mode='prepaid'), count(t.id) FILTER (WHERE t.billing_mode='postpaid'),
		       count(t.id) FILTER (WHERE t.billing_mode='unlimited'),
		       coalesce(sum(inv.invoiced),0)::bigint, coalesce(sum(inv.collected),0)::bigint, coalesce(sum(inv.outstanding),0)::bigint,
		       coalesce(sum(use.minutes),0)::bigint, coalesce(sum(use.cost),0)::bigint
		FROM t LEFT JOIN kams k ON k.id=t.kam_id LEFT JOIN inv ON inv.tenant_id=t.id LEFT JOIN use ON use.tenant_id=t.id
		GROUP BY 1,2,3 ORDER BY 12 DESC, 2`, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []row{}
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.KAMID, &x.KAM, &x.Team, &x.Customers, &x.New, &x.Active, &x.Prepaid, &x.Postpaid, &x.Unlimited,
			&x.Invoiced, &x.Collected, &x.Outstanding, &x.Minutes, &x.UsageMinor); err != nil {
			return err
		}
		out = append(out, x)
	}
	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="kam-sales-%s-%s.csv"`, from.Format("20060102"), to.Format("20060102")))
		cw := csv.NewWriter(w)
		cw.Write([]string{"KAM", "Team", "Customers", "New", "Active", "Prepaid", "Postpaid", "Unlimited", "Invoiced BDT", "Collected BDT", "Outstanding BDT", "Minutes", "Usage BDT"})
		tk := func(m int64) string { return fmt.Sprintf("%.2f", float64(m)/100) }
		for _, x := range out {
			cw.Write([]string{x.KAM, x.Team, fmt.Sprint(x.Customers), fmt.Sprint(x.New), fmt.Sprint(x.Active), fmt.Sprint(x.Prepaid),
				fmt.Sprint(x.Postpaid), fmt.Sprint(x.Unlimited), tk(x.Invoiced), tk(x.Collected), tk(x.Outstanding), fmt.Sprint(x.Minutes), tk(x.UsageMinor)})
		}
		cw.Flush()
		return cw.Error()
	}
	httpx.JSON(w, 200, map[string]any{"from": from.Format("2006-01-02"), "to": to.Format("2006-01-02"), "rows": out})
	return nil
}

func (h *Handler) customers(w http.ResponseWriter, r *http.Request) error {
	from, to, err := period(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT t.id::text, t.name, t.slug, t.status, t.billing_mode, t.acquisition_channel, t.created_at,
		coalesce((SELECT sum(total_minor) FROM invoices i WHERE i.tenant_id=t.id AND i.status='paid' AND i.created_at BETWEEN $2 AND $3),0)::bigint,
		coalesce((SELECT sum(billsec)/60 FROM cdrs c WHERE c.tenant_id=t.id AND c.started_at BETWEEN $2 AND $3),0)::bigint
		FROM tenants t WHERE t.kam_id::text=$1 AND t.status<>'archived' ORDER BY 8 DESC, t.name`, r.PathValue("id"), from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, slug, st, mode, ch string
		var created time.Time
		var paid, minutes int64
		if err := rows.Scan(&id, &name, &slug, &st, &mode, &ch, &created, &paid, &minutes); err != nil {
			return err
		}
		out = append(out, map[string]any{"id": id, "name": name, "slug": slug, "status": st, "billing_mode": mode, "channel": ch,
			"created_at": created, "collected_minor": paid, "minutes": minutes})
	}
	httpx.JSON(w, 200, map[string]any{"customers": out})
	return nil
}
