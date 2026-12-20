// Package payments runs checkout and server-verified completion through pluggable gateways
// (SSLCommerz, bKash tokenized checkout, and a mock gateway for local/staging).
//
// Activation rule: only a payment verified server-to-server (validation/execute API, amount,
// currency and our tran_id all matching) marks a payment succeeded and runs its success handler.
// Browser return pages only show status.
package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type Payment struct {
	ID          string  `json:"id"`
	TranID      string  `json:"tran_id"`
	Gateway     string  `json:"gateway"`
	Purpose     string  `json:"purpose"`
	TenantID    *string `json:"tenant_id,omitempty"`
	SignupID    *string `json:"signup_id,omitempty"`
	RefID       string  `json:"ref_id,omitempty"`
	AmountMinor int64   `json:"amount_minor"`
	Currency    string  `json:"currency"`
	Status      string  `json:"status"`
	RedirectURL string  `json:"redirect_url,omitempty"`
}

type Customer struct {
	Name, Email, Mobile string
}

// Gateway is implemented by each payment provider adapter.
type Gateway interface {
	Name() string
	// Init starts a hosted checkout and returns the URL to send the customer to.
	Init(ctx context.Context, p *Payment, c Customer, urls CallbackURLs) (redirectURL, session string, err error)
	// Verify authenticates a callback with the provider's server API and returns the verified result.
	Verify(ctx context.Context, r *http.Request) (*Verified, error)
}

type CallbackURLs struct {
	Success, Fail, Cancel, IPN string
}

type Verified struct {
	TranID       string
	GatewayTxnID string
	AmountMinor  int64
	Currency     string
	Succeeded    bool
	Raw          map[string]any
}

// SuccessHandler runs inside the completion transaction. It must be idempotent.
type SuccessHandler func(ctx context.Context, tx pgx.Tx, p *Payment) error

type Service struct {
	D        *app.Deps
	Gateways map[string]Gateway
	handlers map[string]SuccessHandler
}

func NewService(d *app.Deps) *Service {
	s := &Service{D: d, Gateways: map[string]Gateway{}, handlers: map[string]SuccessHandler{}}
	if d.Cfg.Env != "production" {
		s.Gateways["mock"] = &Mock{Key: d.Cfg.JWTSigningKey, Base: d.Cfg.APIBaseURL}
	}
	if d.Cfg.SSLCommerz.StoreID != "" {
		s.Gateways["sslcommerz"] = NewSSLCommerz(d.Cfg.SSLCommerz)
	}
	if d.Cfg.BKash.AppKey != "" {
		s.Gateways["bkash"] = NewBKash(d.Cfg.BKash)
	}
	return s
}

func (s *Service) OnSuccess(purpose string, h SuccessHandler) { s.handlers[purpose] = h }

// Available lists enabled gateways for the checkout page.
func (s *Service) Available() []string {
	var out []string
	for _, n := range []string{"sslcommerz", "bkash", "mock"} {
		if _, ok := s.Gateways[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

type CheckoutRequest struct {
	Purpose     string
	Gateway     string
	TenantID    *string
	SignupID    *string
	RefID       string
	AmountMinor int64
	Customer    Customer
	ReturnPath  string // where the status page should send the user, e.g. /signup/status
}

// Checkout creates the payment row and starts the gateway session.
func (s *Service) Checkout(ctx context.Context, req CheckoutRequest) (*Payment, error) {
	if req.Gateway == "" {
		req.Gateway = s.D.Cfg.DefaultGateway
	}
	gw, ok := s.Gateways[req.Gateway]
	if !ok {
		return nil, httpx.BadRequest("payment method not available: " + req.Gateway)
	}
	if req.AmountMinor <= 0 {
		return nil, httpx.BadRequest("amount must be positive")
	}
	p := &Payment{TranID: "RT" + strings.ToUpper(security.RandomToken(9)), Gateway: gw.Name(), Purpose: req.Purpose,
		TenantID: req.TenantID, SignupID: req.SignupID, RefID: req.RefID, AmountMinor: req.AmountMinor, Currency: "BDT", Status: "initiated"}
	p.TranID = strings.NewReplacer("-", "X", "_", "Y").Replace(p.TranID)
	if err := s.D.DB.QueryRow(ctx, `INSERT INTO payments(tran_id,gateway,purpose,tenant_id,signup_id,ref_id,amount_minor,currency)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8) RETURNING id`, p.TranID, p.Gateway, p.Purpose, p.TenantID, p.SignupID, p.RefID, p.AmountMinor, p.Currency).Scan(&p.ID); err != nil {
		return nil, err
	}
	base := s.D.Cfg.APIBaseURL + "/public/v1/payments/" + gw.Name()
	ret := url.QueryEscape(req.ReturnPath)
	urls := CallbackURLs{
		Success: base + "/return?tran_id=" + p.TranID + "&next=" + ret,
		Fail:    base + "/return?tran_id=" + p.TranID + "&next=" + ret,
		Cancel:  base + "/return?tran_id=" + p.TranID + "&next=" + ret,
		IPN:     base + "/ipn",
	}
	redirect, session, err := gw.Init(ctx, p, req.Customer, urls)
	if err != nil {
		s.D.DB.Exec(ctx, `UPDATE payments SET status='failed', updated_at=now() WHERE id=$1`, p.ID)
		return nil, fmt.Errorf("gateway init: %w", err)
	}
	p.RedirectURL, p.Status = redirect, "pending"
	_, err = s.D.DB.Exec(ctx, `UPDATE payments SET status='pending', redirect_url=$2, gateway_session=$3, updated_at=now() WHERE id=$1`, p.ID, redirect, session)
	return p, err
}

var ErrMismatch = errors.New("verified payment does not match our record")

// Complete applies a verified gateway result exactly once.
func (s *Service) Complete(ctx context.Context, gateway string, v *Verified) (*Payment, error) {
	var p Payment
	err := db.InTx(ctx, s.D.DB, func(tx pgx.Tx) error {
		var ref *string
		if err := tx.QueryRow(ctx, `SELECT id,tran_id,gateway,purpose,tenant_id,signup_id,ref_id,amount_minor,currency,status
			FROM payments WHERE tran_id=$1 FOR UPDATE`, v.TranID).Scan(&p.ID, &p.TranID, &p.Gateway, &p.Purpose, &p.TenantID, &p.SignupID,
			&ref, &p.AmountMinor, &p.Currency, &p.Status); err != nil {
			return err
		}
		if ref != nil {
			p.RefID = *ref
		}
		raw, _ := json.Marshal(v.Raw)
		if p.Gateway != gateway {
			tx.Exec(ctx, `INSERT INTO payment_events(payment_id,gateway,kind,raw,verified,note) VALUES ($1,$2,'callback',$3,false,'gateway mismatch')`, p.ID, gateway, raw)
			return ErrMismatch
		}
		if p.Status == "succeeded" {
			return nil // duplicate callback: nothing to do
		}
		if !v.Succeeded {
			tx.Exec(ctx, `INSERT INTO payment_events(payment_id,gateway,kind,raw,verified,note) VALUES ($1,$2,'callback',$3,true,'not successful')`, p.ID, gateway, raw)
			_, err := tx.Exec(ctx, `UPDATE payments SET status='failed', updated_at=now() WHERE id=$1 AND status IN ('initiated','pending')`, p.ID)
			p.Status = "failed"
			return err
		}
		if v.AmountMinor != p.AmountMinor || !strings.EqualFold(v.Currency, p.Currency) {
			tx.Exec(ctx, `INSERT INTO payment_events(payment_id,gateway,kind,raw,verified,note) VALUES ($1,$2,'callback',$3,false,'amount/currency mismatch')`, p.ID, gateway, raw)
			return ErrMismatch
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payment_events(payment_id,gateway,kind,raw,verified) VALUES ($1,$2,'callback',$3,true)`, p.ID, gateway, raw); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE payments SET status='succeeded', gateway_txn_id=$2, validated_at=now(), updated_at=now() WHERE id=$1`, p.ID, v.GatewayTxnID); err != nil {
			return err
		}
		p.Status = "succeeded"
		if h := s.handlers[p.Purpose]; h != nil {
			if err := h(ctx, tx, &p); err != nil {
				return fmt.Errorf("success handler %s: %w", p.Purpose, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Service) Get(ctx context.Context, tranID string) (*Payment, error) {
	var p Payment
	err := s.D.DB.QueryRow(ctx, `SELECT id,tran_id,gateway,purpose,tenant_id,signup_id,amount_minor,currency,status FROM payments WHERE tran_id=$1`, tranID).
		Scan(&p.ID, &p.TranID, &p.Gateway, &p.Purpose, &p.TenantID, &p.SignupID, &p.AmountMinor, &p.Currency, &p.Status)
	return &p, err
}

// ---------------------------------------------------------------- HTTP

func (s *Service) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /public/v1/payments/{gateway}/ipn", httpx.H(s.ipn))
	mux.HandleFunc("GET /public/v1/payments/{gateway}/return", httpx.H(s.ret))
	mux.HandleFunc("POST /public/v1/payments/{gateway}/return", httpx.H(s.ret))
	mux.HandleFunc("GET /public/v1/payments/status/{tran_id}", httpx.H(s.status))
	mux.HandleFunc("GET /public/v1/payments/methods", httpx.H(func(w http.ResponseWriter, r *http.Request) error {
		httpx.JSON(w, 200, map[string]any{"methods": s.Available()})
		return nil
	}))
	if m, ok := s.Gateways["mock"].(*Mock); ok {
		mux.HandleFunc("GET /public/v1/payments/mock/pay", httpx.H(func(w http.ResponseWriter, r *http.Request) error { return m.payPage(s, w, r) }))
		mux.HandleFunc("POST /public/v1/payments/mock/submit", httpx.H(func(w http.ResponseWriter, r *http.Request) error { return m.submit(s, w, r) }))
	}
}

func (s *Service) verifyAndComplete(r *http.Request) (*Payment, error) {
	name := r.PathValue("gateway")
	gw, ok := s.Gateways[name]
	if !ok {
		return nil, httpx.ErrNotFound
	}
	v, err := gw.Verify(r.Context(), r)
	if err != nil {
		slog.Warn("payment verify failed", "gateway", name, "err", err)
		return nil, httpx.Err(400, "verify_failed", "payment could not be verified")
	}
	return s.Complete(r.Context(), name, v)
}

// ipn is the server-to-server notification.
func (s *Service) ipn(w http.ResponseWriter, r *http.Request) error {
	p, err := s.verifyAndComplete(r)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"tran_id": p.TranID, "status": p.Status})
	return nil
}

// ret is the browser return. It re-verifies with the gateway (never trusts the browser), then redirects to the status page.
func (s *Service) ret(w http.ResponseWriter, r *http.Request) error {
	tranID := r.URL.Query().Get("tran_id")
	if _, err := s.verifyAndComplete(r); err != nil {
		slog.Info("return without verified success", "tran_id", tranID, "err", err)
	}
	next := r.URL.Query().Get("next")
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		next = "/"
	}
	sep := "?"
	if strings.Contains(next, "?") {
		sep = "&"
	}
	http.Redirect(w, r, s.D.Cfg.PublicBaseURL+next+sep+"tran_id="+url.QueryEscape(tranID), http.StatusSeeOther)
	return nil
}

func (s *Service) status(w http.ResponseWriter, r *http.Request) error {
	p, err := s.Get(r.Context(), r.PathValue("tran_id"))
	if db.IsNoRows(err) {
		return httpx.ErrNotFound
	}
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"tran_id": p.TranID, "status": p.Status, "purpose": p.Purpose, "amount_minor": p.AmountMinor})
	return nil
}

var mockTpl = template.Must(template.New("pay").Parse(`<!doctype html><html><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>Test payment</title>
<style>body{font-family:system-ui;background:#f4f6fb;display:grid;place-items:center;min-height:100vh;margin:0}
.c{background:#fff;padding:32px;border-radius:16px;box-shadow:0 8px 30px #0001;max-width:380px;width:100%}
.b{display:block;width:100%;padding:12px;margin-top:12px;border-radius:10px;border:0;font-size:16px;cursor:pointer}
.ok{background:#16a34a;color:#fff}.no{background:#e5e7eb}.tag{background:#fef3c7;color:#92400e;padding:4px 8px;border-radius:6px;font-size:12px}</style>
</head><body><div class="c"><span class="tag">TEST GATEWAY: no real money</span><h2>Pay ৳{{.Amount}}</h2>
<p>Reference {{.TranID}}</p>
<form method="post" action="/public/v1/payments/mock/submit"><input type="hidden" name="tran_id" value="{{.TranID}}">
<button class="b ok" name="outcome" value="success">Pay now</button>
<button class="b no" name="outcome" value="fail">Simulate failure</button></form></div></body></html>`))
