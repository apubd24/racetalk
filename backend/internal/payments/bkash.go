package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/apubd24/racetalk/backend/internal/config"
)

// BKash adapter for the tokenized checkout API (grant token -> create -> customer approves -> execute).
// The callback carries paymentID and status; the server-side Execute call is the verification.
// Check bKash's current developer docs (API version path) before going live.
type BKash struct {
	creds config.GatewayCreds
	Base  string
	HTTP  *http.Client

	mu       sync.Mutex
	token    string
	tokenExp time.Time
}

func NewBKash(c config.GatewayCreds) *BKash {
	base := "https://tokenized.pay.bka.sh/v1.2.0-beta"
	if c.Sandbox {
		base = "https://tokenized.sandbox.bka.sh/v1.2.0-beta"
	}
	return &BKash{creds: c, Base: base, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

func (b *BKash) Name() string { return "bkash" }

func (b *BKash) call(ctx context.Context, path string, body any, auth bool, out any) error {
	j, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", b.Base+path, bytes.NewReader(j))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if auth {
		tok, err := b.grant(ctx)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", tok)
		req.Header.Set("X-APP-Key", b.creds.AppKey)
	} else {
		req.Header.Set("username", b.creds.Username)
		req.Header.Set("password", b.creds.Password)
	}
	res, err := b.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("bkash %s: http %d", path, res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (b *BKash) grant(ctx context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.token != "" && time.Now().Before(b.tokenExp) {
		return b.token, nil
	}
	var out struct {
		IDToken   string `json:"id_token"`
		ExpiresIn int    `json:"expires_in"`
		StatusMsg string `json:"statusMessage"`
	}
	if err := b.call(ctx, "/tokenized/checkout/token/grant", map[string]string{"app_key": b.creds.AppKey, "app_secret": b.creds.AppSecret}, false, &out); err != nil {
		return "", err
	}
	if out.IDToken == "" {
		return "", fmt.Errorf("bkash grant: %s", out.StatusMsg)
	}
	b.token = out.IDToken
	b.tokenExp = time.Now().Add(time.Duration(max(out.ExpiresIn-60, 60)) * time.Second)
	return b.token, nil
}

func (b *BKash) Init(ctx context.Context, p *Payment, c Customer, u CallbackURLs) (string, string, error) {
	var out struct {
		PaymentID     string `json:"paymentID"`
		BkashURL      string `json:"bkashURL"`
		StatusCode    string `json:"statusCode"`
		StatusMessage string `json:"statusMessage"`
	}
	err := b.call(ctx, "/tokenized/checkout/create", map[string]string{
		"mode": "0011", "payerReference": c.Mobile, "callbackURL": u.Success,
		"amount": taka(p.AmountMinor), "currency": "BDT", "intent": "sale", "merchantInvoiceNumber": p.TranID,
	}, true, &out)
	if err != nil {
		return "", "", err
	}
	if out.BkashURL == "" {
		return "", "", fmt.Errorf("bkash create: %s %s", out.StatusCode, out.StatusMessage)
	}
	return out.BkashURL, out.PaymentID, nil
}

func (b *BKash) Verify(ctx context.Context, r *http.Request) (*Verified, error) {
	q := r.URL.Query()
	paymentID, status, tran := q.Get("paymentID"), q.Get("status"), q.Get("tran_id")
	if status != "success" || paymentID == "" {
		return &Verified{TranID: tran, Succeeded: false, Raw: map[string]any{"status": status}}, nil
	}
	var out map[string]any
	if err := b.call(ctx, "/tokenized/checkout/execute", map[string]string{"paymentID": paymentID}, true, &out); err != nil {
		return nil, err
	}
	str := func(k string) string { x, _ := out[k].(string); return x }
	amt, err := parseTaka(str("amount"))
	if err != nil {
		return nil, fmt.Errorf("bkash execute: %s", str("statusMessage"))
	}
	return &Verified{
		TranID: str("merchantInvoiceNumber"), GatewayTxnID: str("trxID"), AmountMinor: amt, Currency: str("currency"),
		Succeeded: str("transactionStatus") == "Completed", Raw: out,
	}, nil
}
