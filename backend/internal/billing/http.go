package billing

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/catalogue"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/events"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/payments"
)

type Handler struct {
	D        *app.Deps
	Payments *payments.Service
}

func (h *Handler) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/v1/billing/summary", wrap(httpx.H(h.summary)))
	mux.Handle("GET /api/v1/billing/ledger", wrap(httpx.H(h.ledger)))
	mux.Handle("GET /api/v1/billing/invoices", wrap(httpx.H(h.invoices)))
	mux.Handle("GET /api/v1/billing/invoices/{id}", wrap(httpx.H(h.invoice)))
	mux.Handle("POST /api/v1/billing/topup", wrap(httpx.H(h.topup)))
	mux.Handle("POST /api/v1/billing/bundles/{code}/buy", wrap(httpx.H(h.buyBundle)))
	mux.Handle("POST /api/v1/billing/invoices/{id}/pay", wrap(httpx.H(h.payInvoice)))
	mux.Handle("POST /api/v1/billing/change-package", wrap(httpx.H(h.changePackage)))
}

// RegisterPaymentHandlers wires wallet-related payment purposes.
func RegisterPaymentHandlers(ps *payments.Service, vatPct int) {
	ps.OnSuccess("topup", func(ctx context.Context, tx pgx.Tx, p *payments.Payment) error {
		if _, _, err := Post(ctx, tx, Entry{TenantID: *p.TenantID, AmountMinor: p.AmountMinor, Kind: "payment",
			Description: "Wallet top-up via " + p.Gateway, RefType: "payment", RefID: p.TranID, IdempotencyKey: "payment:" + p.TranID}); err != nil {
			return err
		}
		if err := SettleOpenInvoices(ctx, tx, *p.TenantID); err != nil {
			return err
		}
		return events.Emit(ctx, tx, p.TenantID, "wallet.topped_up", map[string]any{"amount_minor": p.AmountMinor, "tran_id": p.TranID})
	})
	ps.OnSuccess("invoice", func(ctx context.Context, tx pgx.Tx, p *payments.Payment) error {
		if _, _, err := Post(ctx, tx, Entry{TenantID: *p.TenantID, AmountMinor: p.AmountMinor, Kind: "invoice_settle",
			Description: "Invoice payment", RefType: "invoice", RefID: p.RefID, IdempotencyKey: "payment:" + p.TranID}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE invoices SET status='paid', paid_at=now() WHERE id=$1 AND tenant_id=$2`, p.RefID, *p.TenantID); err != nil {
			return err
		}
		return SettleOpenInvoices(ctx, tx, *p.TenantID)
	})
	ps.OnSuccess("bundle", func(ctx context.Context, tx pgx.Tx, p *payments.Payment) error {
		if _, _, err := Post(ctx, tx, Entry{TenantID: *p.TenantID, AmountMinor: p.AmountMinor, Kind: "payment",
			Description: "Payment for " + p.RefID, RefType: "payment", RefID: p.TranID, IdempotencyKey: "payment:" + p.TranID}); err != nil {
			return err
		}
		b, err := catalogue.BundleByCode(ctx, tx, p.RefID)
		if err != nil {
			return err
		}
		return BuyBundleFromWallet(ctx, tx, *p.TenantID, b, vatPct, p.TranID)
	})
}

type Summary struct {
	BillingMode     string             `json:"billing_mode"`
	Currency        string             `json:"currency"`
	BalanceMinor    int64              `json:"balance_minor"`
	CreditLimit     int64              `json:"credit_limit_minor"`
	Package         string             `json:"package"`
	PackageName     string             `json:"package_name"`
	SubStatus       string             `json:"subscription_status"`
	Cycle           string             `json:"billing_cycle"`
	PeriodEnd       time.Time          `json:"current_period_end"`
	TrialEndsAt     *time.Time         `json:"trial_ends_at"`
	Minutes         []MinuteSummary    `json:"minutes"`
	OpenInvoices    int64              `json:"open_invoices_minor"`
	UsageThisPeriod int64              `json:"usage_this_period_minor"`
	Limits          map[string]int     `json:"limits"`
	Entitlements    map[string]any     `json:"entitlements"`
	Bundles         []catalogue.Bundle `json:"available_bundles"`
	Methods         []string           `json:"payment_methods"`
}

func (h *Handler) summary(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var s Summary
	var start time.Time
	err = h.D.DB.QueryRow(ctx, `SELECT tn.billing_mode, w.currency, w.balance_minor, w.credit_limit_minor, p.code, p.name, sb.status, sb.billing_cycle,
		sb.current_period_start, sb.current_period_end, sb.trial_ends_at
		FROM tenants tn JOIN wallets w ON w.tenant_id=tn.id
		JOIN subscriptions sb ON sb.tenant_id=tn.id AND sb.status IN ('trialing','active','past_due')
		JOIN package_versions v ON v.id=sb.package_version_id JOIN packages p ON p.id=v.package_id WHERE tn.id=$1`, t).
		Scan(&s.BillingMode, &s.Currency, &s.BalanceMinor, &s.CreditLimit, &s.Package, &s.PackageName, &s.SubStatus, &s.Cycle, &start, &s.PeriodEnd, &s.TrialEndsAt)
	if err != nil {
		return httpx.Err(404, "no_subscription", "no active subscription")
	}
	if s.Minutes, err = Minutes(ctx, h.D.DB, t); err != nil {
		return err
	}
	h.D.DB.QueryRow(ctx, `SELECT COALESCE(sum(total_minor),0) FROM invoices WHERE tenant_id=$1 AND status IN ('open','overdue')`, t).Scan(&s.OpenInvoices)
	h.D.DB.QueryRow(ctx, `SELECT COALESCE(-sum(amount_minor),0) FROM ledger_entries WHERE tenant_id=$1 AND kind='usage' AND created_at >= $2`, t, start).Scan(&s.UsageThisPeriod)
	if plan, err := PlanOf(ctx, h.D.DB, t); err == nil {
		s.Limits, s.Entitlements = plan.Limits, plan.Entitlements
	}
	s.Bundles, _ = catalogue.Bundles(ctx, h.D.DB)
	s.Methods = h.Payments.Available()
	httpx.JSON(w, 200, s)
	return nil
}

func (h *Handler) ledger(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT id,amount_minor,kind,description,balance_after,created_at FROM ledger_entries WHERE tenant_id=$1 ORDER BY id DESC LIMIT 200`, t)
	if err != nil {
		return err
	}
	type L struct {
		ID      int64     `json:"id"`
		Amount  int64     `json:"amount_minor"`
		Kind    string    `json:"kind"`
		Desc    string    `json:"description"`
		Balance int64     `json:"balance_after"`
		At      time.Time `json:"created_at"`
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (L, error) {
		var l L
		err := r.Scan(&l.ID, &l.Amount, &l.Kind, &l.Desc, &l.Balance, &l.At)
		return l, err
	})
	if out == nil {
		out = []L{}
	}
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"entries": out})
	return nil
}

type Invoice struct {
	ID       string     `json:"id"`
	Number   string     `json:"number"`
	Kind     string     `json:"kind"`
	Status   string     `json:"status"`
	Subtotal int64      `json:"subtotal_minor"`
	VAT      int64      `json:"vat_minor"`
	Total    int64      `json:"total_minor"`
	DueAt    *time.Time `json:"due_at"`
	PaidAt   *time.Time `json:"paid_at"`
	Created  time.Time  `json:"created_at"`
}

func (h *Handler) invoices(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT id,number,kind,status,subtotal_minor,vat_minor,total_minor,due_at,paid_at,created_at
		FROM invoices WHERE tenant_id=$1 ORDER BY created_at DESC`, t)
	if err != nil {
		return err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invoice, error) {
		var i Invoice
		err := r.Scan(&i.ID, &i.Number, &i.Kind, &i.Status, &i.Subtotal, &i.VAT, &i.Total, &i.DueAt, &i.PaidAt, &i.Created)
		return i, err
	})
	if out == nil {
		out = []Invoice{}
	}
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"invoices": out})
	return nil
}

var invoiceTpl = template.Must(template.New("inv").Funcs(template.FuncMap{
	"taka": func(m int64) string { return fmt.Sprintf("৳%.2f", float64(m)/100) },
}).Parse(`<!doctype html><html><head><meta charset="utf-8"><title>Invoice {{.Inv.Number}}</title>
<style>body{font-family:Inter,"Noto Sans Bengali",system-ui;max-width:760px;margin:40px auto;color:#111}h1{font-size:22px}
table{width:100%;border-collapse:collapse;margin-top:20px}td,th{padding:8px;border-bottom:1px solid #e5e7eb;text-align:left}
.r{text-align:right}.muted{color:#6b7280}.tag{display:inline-block;padding:2px 8px;border-radius:6px;background:#eef2ff}
@media print{.noprint{display:none}}</style></head><body>
<button class="noprint" onclick="print()">Print / Save PDF</button>
<h1>raceTalk Tax Invoice</h1><p><b>{{.Inv.Number}}</b> <span class="tag">{{.Inv.Status}}</span><br>
<span class="muted">Issued {{.Inv.Created.Format "02 Jan 2006"}}{{if .Inv.DueAt}} · Due {{.Inv.DueAt.Format "02 Jan 2006"}}{{end}}</span></p>
<p>Billed to: <b>{{.Tenant}}</b></p>
<table><tr><th>Description</th><th class="r">Qty</th><th class="r">Unit</th><th class="r">Amount</th></tr>
{{range .Lines}}<tr><td>{{.Desc}}</td><td class="r">{{.Qty}}</td><td class="r">{{taka .Unit}}</td><td class="r">{{taka .Amount}}</td></tr>{{end}}
<tr><td colspan=3 class="r">Subtotal</td><td class="r">{{taka .Inv.Subtotal}}</td></tr>
<tr><td colspan=3 class="r">VAT</td><td class="r">{{taka .Inv.VAT}}</td></tr>
<tr><td colspan=3 class="r"><b>Total</b></td><td class="r"><b>{{taka .Inv.Total}}</b></td></tr></table>
<p class="muted">Thank you for choosing raceTalk.</p></body></html>`))

func (h *Handler) invoice(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var inv Invoice
	var tenant string
	if err := h.D.DB.QueryRow(r.Context(), `SELECT i.id,i.number,i.kind,i.status,i.subtotal_minor,i.vat_minor,i.total_minor,i.due_at,i.paid_at,i.created_at,t.name
		FROM invoices i JOIN tenants t ON t.id=i.tenant_id WHERE i.id=$1 AND i.tenant_id=$2`, r.PathValue("id"), t).
		Scan(&inv.ID, &inv.Number, &inv.Kind, &inv.Status, &inv.Subtotal, &inv.VAT, &inv.Total, &inv.DueAt, &inv.PaidAt, &inv.Created, &tenant); err != nil {
		return httpx.ErrNotFound
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT description, quantity::text, unit_minor, amount_minor FROM invoice_lines WHERE invoice_id=$1 ORDER BY id`, inv.ID)
	if err != nil {
		return err
	}
	type line struct {
		Desc, Qty    string
		Unit, Amount int64
	}
	lines, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (line, error) {
		var l line
		err := r.Scan(&l.Desc, &l.Qty, &l.Unit, &l.Amount)
		return l, err
	})
	if r.URL.Query().Get("format") == "json" {
		httpx.JSON(w, 200, map[string]any{"invoice": inv, "lines": lines})
		return nil
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return invoiceTpl.Execute(w, map[string]any{"Inv": inv, "Tenant": tenant, "Lines": lines})
}

func (h *Handler) contact(ctx context.Context, tenantID string) payments.Customer {
	var c payments.Customer
	h.D.DB.QueryRow(ctx, `SELECT name, COALESCE(email,''), COALESCE(mobile,'') FROM users WHERE tenant_id=$1 AND role='tenant_admin' ORDER BY created_at LIMIT 1`, tenantID).
		Scan(&c.Name, &c.Email, &c.Mobile)
	return c
}

func (h *Handler) topup(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin", "billing"); err != nil {
		return err
	}
	var in struct {
		AmountMinor int64  `json:"amount_minor"`
		Gateway     string `json:"gateway"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if in.AmountMinor < 10000 || in.AmountMinor > 100000000 {
		return httpx.BadRequest("top-up must be between ৳100 and ৳1,000,000")
	}
	p, err := h.Payments.Checkout(r.Context(), payments.CheckoutRequest{Purpose: "topup", Gateway: in.Gateway, TenantID: &t,
		AmountMinor: in.AmountMinor, Customer: h.contact(r.Context(), t), ReturnPath: "/portal/#/billing"})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"redirect_url": p.RedirectURL, "tran_id": p.TranID})
	return nil
}

// buyBundle: {"pay_with":"wallet"} debits the wallet now; otherwise starts a gateway payment.
func (h *Handler) buyBundle(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin", "billing"); err != nil {
		return err
	}
	var in struct {
		PayWith string `json:"pay_with"`
		Gateway string `json:"gateway"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	b, err := catalogue.BundleByCode(r.Context(), h.D.DB, r.PathValue("code"))
	if err != nil {
		return httpx.ErrNotFound
	}
	if in.PayWith == "wallet" {
		key := fmt.Sprintf("%s:%s:%d", t, b.Code, time.Now().UnixNano())
		err := db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error { return BuyBundleFromWallet(r.Context(), tx, t, b, h.D.Cfg.VATPercent, key) })
		if err == ErrInsufficientFunds {
			return httpx.PaymentRequired("insufficient_balance", "not enough balance; top up or pay by card/bKash")
		}
		if err != nil {
			return err
		}
		httpx.JSON(w, 200, map[string]any{"ok": true, "bundle": b.Code})
		return nil
	}
	amount := b.PriceMinor + VAT(b.PriceMinor, h.D.Cfg.VATPercent)
	p, err := h.Payments.Checkout(r.Context(), payments.CheckoutRequest{Purpose: "bundle", Gateway: in.Gateway, TenantID: &t, RefID: b.Code,
		AmountMinor: amount, Customer: h.contact(r.Context(), t), ReturnPath: "/portal/#/billing"})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"redirect_url": p.RedirectURL, "tran_id": p.TranID})
	return nil
}

func (h *Handler) payInvoice(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var in struct {
		Gateway string `json:"gateway"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var total int64
	var status string
	if err := h.D.DB.QueryRow(r.Context(), `SELECT total_minor, status FROM invoices WHERE id=$1 AND tenant_id=$2`, r.PathValue("id"), t).Scan(&total, &status); err != nil {
		return httpx.ErrNotFound
	}
	if status != "open" && status != "overdue" {
		return httpx.Conflict("invoice is " + status)
	}
	p, err := h.Payments.Checkout(r.Context(), payments.CheckoutRequest{Purpose: "invoice", Gateway: in.Gateway, TenantID: &t, RefID: r.PathValue("id"),
		AmountMinor: total, Customer: h.contact(r.Context(), t), ReturnPath: "/portal/#/billing"})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"redirect_url": p.RedirectURL, "tran_id": p.TranID})
	return nil
}

// changePackage upgrades/downgrades now. The new period starts today; unused time of the old
// period is credited pro rata, the new fee is debited from the wallet (prepaid/unlimited) or billed (postpaid).
func (h *Handler) changePackage(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin"); err != nil {
		return err
	}
	var in struct {
		PackageCode  string `json:"package_code"`
		BillingCycle string `json:"billing_cycle"`
		Seats        int    `json:"seats"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	np, err := catalogue.CurrentByCode(r.Context(), h.D.DB, in.PackageCode)
	if err != nil || np.IsTrial || np.ContactSales {
		return httpx.BadRequest("package not available for self-service change")
	}
	if in.BillingCycle != "yearly" {
		in.BillingCycle = "monthly"
	}
	in.Seats = max(in.Seats, 1)
	var credit, fee int64
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		var subID, pvID, cycle, status string
		var seats int
		var start, end time.Time
		if err := tx.QueryRow(r.Context(), `SELECT id,package_version_id,billing_cycle,seats,status,current_period_start,current_period_end FROM subscriptions
			WHERE tenant_id=$1 AND status IN ('trialing','active','past_due') FOR UPDATE`, t).Scan(&subID, &pvID, &cycle, &seats, &status, &start, &end); err != nil {
			return httpx.Err(404, "no_subscription", "no active subscription")
		}
		old, err := catalogue.ByVersionID(r.Context(), tx, pvID)
		if err != nil {
			return err
		}
		now := time.Now()
		if status != "trialing" && end.After(now) {
			total := end.Sub(start).Seconds()
			left := end.Sub(now).Seconds()
			credit = int64(float64(PriceFor(old, cycle, seats)) * left / total)
		}
		fee = PriceFor(np, in.BillingCycle, in.Seats)
		net := fee - credit
		vat := VAT(max(net, 0), h.D.Cfg.VATPercent)
		key := fmt.Sprintf("change:%s:%d", subID, now.Unix())
		if net > 0 {
			if _, _, err := Post(r.Context(), tx, Entry{TenantID: t, AmountMinor: -(net + vat), Kind: "subscription",
				Description:    fmt.Sprintf("Change to %s (after ৳%.2f credit) incl. VAT", np.Name, float64(credit)/100),
				IdempotencyKey: key, AllowOverdraft: np.BillingMode == "postpaid"}); err != nil {
				if err == ErrInsufficientFunds {
					return httpx.PaymentRequired("insufficient_balance", fmt.Sprintf("top up ৳%.2f to change package", float64(net+vat)/100))
				}
				return err
			}
		} else if net < 0 {
			if _, _, err := Post(r.Context(), tx, Entry{TenantID: t, AmountMinor: -net, Kind: "adjustment",
				Description: "Credit for unused time on " + old.Name, IdempotencyKey: key}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(r.Context(), `UPDATE subscriptions SET status='cancelled' WHERE id=$1`, subID); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE minute_balances SET expires_at=now() WHERE tenant_id=$1 AND source LIKE 'package:%' AND expires_at > now()`, t); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE wallets SET credit_limit_minor=$2 WHERE tenant_id=$1`, t, np.CreditLimitMinor); err != nil {
			return err
		}
		if _, err := StartSubscription(r.Context(), tx, t, np, in.BillingCycle, in.Seats, false, ""); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE tenants SET status='active' WHERE id=$1 AND status IN ('restricted','suspended')`, t); err != nil {
			return err
		}
		lines := []InvoiceLine{{Description: fmt.Sprintf("%s (%s)", np.Name, in.BillingCycle), Quantity: 1, UnitMinor: fee}}
		if credit > 0 {
			lines = append(lines, InvoiceLine{Description: "Credit for unused time on " + old.Name, Quantity: 1, UnitMinor: -credit})
		}
		invStatus := "paid"
		if np.BillingMode == "postpaid" {
			invStatus = "open"
		}
		due := now.AddDate(0, 0, 10)
		if _, _, _, err := CreateInvoice(r.Context(), tx, t, "subscription", invStatus, lines, h.D.Cfg.VATPercent, nil, nil, &due); err != nil {
			return err
		}
		return events.Emit(r.Context(), tx, &t, "subscription.changed", map[string]any{"from": old.Code, "to": np.Code})
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"package": np.Code, "credit_minor": credit, "fee_minor": fee})
	return nil
}
