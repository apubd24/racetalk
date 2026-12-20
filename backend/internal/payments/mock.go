package payments

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"

	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
)

// Mock is a test gateway for local and staging. It is never registered in production.
// Its callbacks are HMAC-signed so the verify path is exercised exactly like a real gateway.
type Mock struct {
	Key  []byte
	Base string
	mu   sync.Mutex
	urls map[string]CallbackURLs
}

func (m *Mock) Name() string { return "mock" }

func (m *Mock) Init(_ context.Context, p *Payment, _ Customer, u CallbackURLs) (string, string, error) {
	m.mu.Lock()
	if m.urls == nil {
		m.urls = map[string]CallbackURLs{}
	}
	m.urls[p.TranID] = u
	m.mu.Unlock()
	return m.Base + "/public/v1/payments/mock/pay?tran_id=" + p.TranID, "mock-" + p.TranID, nil
}

// Sign returns the callback signature for tran_id, amount and outcome.
func (m *Mock) Sign(tranID string, amount int64, outcome string) string {
	return security.HMACSHA256Hex(m.Key, []byte(fmt.Sprintf("mock|%s|%d|%s", tranID, amount, outcome)))
}

func (m *Mock) Verify(_ context.Context, r *http.Request) (*Verified, error) {
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	tran, outcome, sig := r.Form.Get("tran_id"), r.Form.Get("outcome"), r.Form.Get("sig")
	amount, err := strconv.ParseInt(r.Form.Get("amount"), 10, 64)
	if err != nil {
		return nil, errors.New("amount missing")
	}
	if !security.ConstantTimeEqual(sig, m.Sign(tran, amount, outcome)) {
		return nil, errors.New("bad signature")
	}
	return &Verified{TranID: tran, GatewayTxnID: "MOCK-" + tran, AmountMinor: amount, Currency: "BDT",
		Succeeded: outcome == "success", Raw: map[string]any{"tran_id": tran, "outcome": outcome, "amount": amount}}, nil
}

func (m *Mock) payPage(s *Service, w http.ResponseWriter, r *http.Request) error {
	p, err := s.Get(r.Context(), r.URL.Query().Get("tran_id"))
	if err != nil {
		return httpx.ErrNotFound
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return mockTpl.Execute(w, map[string]any{"TranID": p.TranID, "Amount": fmt.Sprintf("%.2f", float64(p.AmountMinor)/100)})
}

func (m *Mock) submit(s *Service, w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return httpx.BadRequest("bad form")
	}
	p, err := s.Get(r.Context(), r.Form.Get("tran_id"))
	if err != nil {
		return httpx.ErrNotFound
	}
	outcome := "fail"
	if r.Form.Get("outcome") == "success" {
		outcome = "success"
	}
	m.mu.Lock()
	u, ok := m.urls[p.TranID]
	m.mu.Unlock()
	if !ok {
		u.Success = m.Base + "/public/v1/payments/mock/return?tran_id=" + p.TranID
	}
	target := u.Success
	if outcome != "success" && u.Fail != "" {
		target = u.Fail
	}
	target += fmt.Sprintf("&amount=%d&outcome=%s&sig=%s", p.AmountMinor, outcome, m.Sign(p.TranID, p.AmountMinor, outcome))
	http.Redirect(w, r, target, http.StatusSeeOther)
	return nil
}
