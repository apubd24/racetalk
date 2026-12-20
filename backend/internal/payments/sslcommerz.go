package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/apubd24/racetalk/backend/internal/config"
)

// SSLCommerz adapter (hosted checkout v4 + validation API).
// Check the current SSLCommerz developer docs before going live; field names below follow the v4 API.
type SSLCommerz struct {
	StoreID, Password, Base string
	HTTP                    *http.Client
}

func NewSSLCommerz(c config.GatewayCreds) *SSLCommerz {
	base := "https://securepay.sslcommerz.com"
	if c.Sandbox {
		base = "https://sandbox.sslcommerz.com"
	}
	return &SSLCommerz{StoreID: c.StoreID, Password: c.Password, Base: base, HTTP: &http.Client{Timeout: 20 * time.Second}}
}

func (s *SSLCommerz) Name() string { return "sslcommerz" }

func taka(minor int64) string { return fmt.Sprintf("%.2f", float64(minor)/100) }

func parseTaka(s string) (int64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, err
	}
	return int64(math.Round(f * 100)), nil
}

func (s *SSLCommerz) Init(ctx context.Context, p *Payment, c Customer, u CallbackURLs) (string, string, error) {
	f := url.Values{
		"store_id": {s.StoreID}, "store_passwd": {s.Password},
		"total_amount": {taka(p.AmountMinor)}, "currency": {p.Currency}, "tran_id": {p.TranID},
		"success_url": {u.Success}, "fail_url": {u.Fail}, "cancel_url": {u.Cancel}, "ipn_url": {u.IPN},
		"cus_name": {c.Name}, "cus_email": {c.Email}, "cus_phone": {c.Mobile},
		"cus_add1": {"N/A"}, "cus_city": {"Dhaka"}, "cus_country": {"Bangladesh"},
		"shipping_method": {"NO"}, "num_of_item": {"1"},
		"product_name": {"raceTalk " + p.Purpose}, "product_category": {"telecom service"}, "product_profile": {"non-physical-goods"},
		"value_a": {p.Purpose},
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", s.Base+"/gwprocess/v4/api.php", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.HTTP.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	var out struct {
		Status         string `json:"status"`
		FailedReason   string `json:"failedreason"`
		GatewayPageURL string `json:"GatewayPageURL"`
		SessionKey     string `json:"sessionkey"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", "", err
	}
	if out.Status != "SUCCESS" || out.GatewayPageURL == "" {
		return "", "", fmt.Errorf("sslcommerz init: %s %s", out.Status, out.FailedReason)
	}
	return out.GatewayPageURL, out.SessionKey, nil
}

// Verify calls the validation API with val_id; it never trusts posted amounts or statuses.
func (s *SSLCommerz) Verify(ctx context.Context, r *http.Request) (*Verified, error) {
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	valID := r.Form.Get("val_id")
	tran := r.Form.Get("tran_id")
	if valID == "" {
		// fail/cancel callbacks carry no val_id
		return &Verified{TranID: tran, Succeeded: false, Raw: map[string]any{"status": r.Form.Get("status")}}, nil
	}
	q := url.Values{"val_id": {valID}, "store_id": {s.StoreID}, "store_passwd": {s.Password}, "format": {"json"}}
	req, _ := http.NewRequestWithContext(ctx, "GET", s.Base+"/validator/api/validationserverAPI.php?"+q.Encode(), nil)
	res, err := s.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var v map[string]any
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		return nil, err
	}
	str := func(k string) string { x, _ := v[k].(string); return x }
	status := str("status")
	if str("tran_id") == "" {
		return nil, errors.New("validation response missing tran_id")
	}
	amt, err := parseTaka(str("amount"))
	if err != nil {
		return nil, err
	}
	cur := str("currency_type")
	if cur == "" {
		cur = str("currency")
	}
	if cur == "BDT" && str("currency_amount") != "" {
		if a, err := parseTaka(str("currency_amount")); err == nil {
			amt = a
		}
	}
	return &Verified{
		TranID: str("tran_id"), GatewayTxnID: str("bank_tran_id"), AmountMinor: amt, Currency: cur,
		Succeeded: status == "VALID" || status == "VALIDATED", Raw: v,
	}, nil
}
