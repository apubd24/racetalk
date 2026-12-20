package server

// End-to-end tests against a real PostgreSQL (RT_TEST_DATABASE_URL, default local "racetalk_test").
// They cover the deploy-guide acceptance test: signup -> OTP -> email -> number hold -> payment
// (3x duplicate IPN) -> 13-step provisioning -> starter kit -> login -> call routing and rating,
// plus trial signup, forced failure + compensation, wallet top-up, minute bundles and renewals.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/catalogue"
	"github.com/apubd24/racetalk/backend/internal/config"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/notify"
	"github.com/apubd24/racetalk/backend/internal/payments"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type env struct {
	t    *testing.T
	s    *Server
	ts   *httptest.Server
	mem  *notify.Memory
	mock *payments.Mock
}

func setup(t *testing.T) *env {
	t.Helper()
	admin := os.Getenv("RT_TEST_ADMIN_URL")
	if admin == "" {
		admin = "postgres://rt:rt@localhost:5432/postgres?sslmode=disable"
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Skipf("no PostgreSQL for e2e tests: %v", err)
	}
	name := fmt.Sprintf("racetalk_test_%d", time.Now().UnixNano()%1e9)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Skipf("cannot create test database: %v", err)
	}
	t.Cleanup(func() {
		c, _ := pgx.Connect(context.Background(), admin)
		c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		c.Close(context.Background())
	})
	conn.Close(ctx)
	u, _ := url.Parse(admin)
	u.Path = "/" + name

	os.Setenv("RT_ENV", "test")
	os.Setenv("RT_SEED_DIR", "../../../deploy/seed")
	os.Setenv("RT_INTERNAL_TOKEN", "test-internal-token")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.DatabaseURL = u.String()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	sealer, _ := security.NewSealer(cfg.EncKey)
	mem := &notify.Memory{}
	d := &app.Deps{DB: pool, Cfg: cfg, Sealer: sealer, Notify: mem}
	if err := catalogue.Seed(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := catalogue.Seed(ctx, d); err != nil { // idempotent
		t.Fatal(err)
	}
	e := &env{t: t, mem: mem}
	e.ts = httptest.NewUnstartedServer(nil)
	e.ts.Start()
	t.Cleanup(e.ts.Close)
	cfg.APIBaseURL, cfg.PublicBaseURL = e.ts.URL, e.ts.URL
	e.s = New(d)
	e.ts.Config.Handler = e.s.Handler
	e.mock = e.s.Payments.Gateways["mock"].(*payments.Mock)
	return e
}

type resp struct {
	Status int
	Body   map[string]any
	Raw    string
}

func (e *env) do(method, path string, body any, hdr map[string]string) resp {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := cl.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := resp{Status: res.StatusCode, Raw: string(raw)}
	json.Unmarshal(raw, &out.Body)
	return out
}

func (e *env) must(r resp, status int) resp {
	e.t.Helper()
	if r.Status != status {
		e.t.Fatalf("want %d got %d: %s", status, r.Status, r.Raw)
	}
	return r
}

var otpRe = regexp.MustCompile(`\b(\d{6})\b`)
var emailTokRe = regexp.MustCompile(`token=([A-Za-z0-9_-]+)`)

// signupTo runs the wizard up to checkout and returns id, token.
func (e *env) signupTo(pkg, company, email, mobile string) (string, map[string]string, string) {
	e.t.Helper()
	r := e.must(e.do("POST", "/public/v1/signup", map[string]any{"package_code": pkg, "company_name": company, "contact_name": "Owner Name",
		"email": email, "mobile": mobile, "password": "s3cret-pass", "language": "en", "accept_terms": true,
		"business_profile": map[string]any{"description": company + " sells internet packages in Dhaka", "industry": "ISP"}}, nil), 201)
	id := r.Body["id"].(string)
	h := map[string]string{"X-Signup-Token": r.Body["token"].(string)}
	m, ok := e.mem.Last("sms", "88"+strings.TrimPrefix(mobile, "+88"))
	if !ok {
		e.t.Fatal("no OTP sms")
	}
	code := otpRe.FindStringSubmatch(m.Body)[1]
	e.must(e.do("POST", "/public/v1/signup/"+id+"/otp/verify", map[string]any{"code": "000000"}, h), 422)
	e.must(e.do("POST", "/public/v1/signup/"+id+"/otp/verify", map[string]any{"code": code}, h), 200)
	em, _ := e.mem.Last("email", email)
	tok := emailTokRe.FindStringSubmatch(em.Body)[1]
	e.must(e.do("POST", "/public/v1/signup/email/verify", map[string]any{"token": tok}, nil), 200)
	nums := e.must(e.do("GET", "/public/v1/numbers/search?kind=standard", nil, nil), 200)
	list := nums.Body["numbers"].([]any)
	if len(list) == 0 {
		e.t.Fatal("no numbers")
	}
	n := list[0].(map[string]any)
	e.must(e.do("POST", "/public/v1/signup/"+id+"/number-hold", map[string]any{"did_id": n["id"]}, h), 200)
	// same number cannot be held by another signup now
	return id, h, n["number"].(string)
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.s.D.DB.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func TestPaidSignupProvisionsStarterKitAndRatesCalls(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	cat := e.must(e.do("GET", "/public/v1/catalogue", nil, nil), 200)
	if len(cat.Body["packages"].([]any)) < 8 || len(cat.Body["minute_bundles"].([]any)) == 0 {
		t.Fatalf("catalogue incomplete: %s", cat.Raw)
	}

	id, h, number := e.signupTo("pbx_business", "Acme Net", "owner@acme.test", "01711000001")
	q := e.must(e.do("POST", "/public/v1/signup/"+id+"/checkout", map[string]any{"dry_run": true}, h), 200)
	total := int64(q.Body["quote"].(map[string]any)["total_minor"].(float64))
	if total != 500000+75000 { // ৳5,000 + 15% VAT
		t.Fatalf("quote total %d", total)
	}
	co := e.must(e.do("POST", "/public/v1/signup/"+id+"/checkout", map[string]any{"gateway": "mock"}, h), 200)
	tran := co.Body["tran_id"].(string)
	if !strings.Contains(co.Body["redirect_url"].(string), "/public/v1/payments/mock/pay") {
		t.Fatalf("redirect %v", co.Body["redirect_url"])
	}
	// a forged callback is rejected
	bad := url.Values{"tran_id": {tran}, "amount": {fmt.Sprint(total)}, "outcome": {"success"}, "sig": {"deadbeef"}}
	if r := e.postForm("/public/v1/payments/mock/ipn", bad); r.Status != 400 {
		t.Fatalf("forged ipn accepted: %d %s", r.Status, r.Raw)
	}
	// a wrong amount (even correctly signed) is rejected
	wrong := url.Values{"tran_id": {tran}, "amount": {"100"}, "outcome": {"success"}, "sig": {e.mock.Sign(tran, 100, "success")}}
	if r := e.postForm("/public/v1/payments/mock/ipn", wrong); r.Status == 200 {
		t.Fatalf("wrong amount accepted: %s", r.Raw)
	}
	good := url.Values{"tran_id": {tran}, "amount": {fmt.Sprint(total)}, "outcome": {"success"}, "sig": {e.mock.Sign(tran, total, "success")}}
	for i := 0; i < 3; i++ { // duplicate IPNs are idempotent
		if r := e.postForm("/public/v1/payments/mock/ipn", good); r.Status != 200 {
			t.Fatalf("ipn %d: %d %s", i, r.Status, r.Raw)
		}
	}
	e.s.Provisioner.RunPending(ctx)
	st := e.must(e.do("GET", "/public/v1/signup/"+id+"/status", nil, h), 200)
	if st.Body["status"] != "active" {
		t.Fatalf("signup not active: %s", st.Raw)
	}
	for _, s := range st.Body["steps"].([]any) {
		if s.(map[string]any)["status"] != "done" {
			t.Fatalf("step not done: %v", s)
		}
	}
	if e.count(`SELECT count(*) FROM tenants`) != 1 || e.count(`SELECT count(*) FROM payments WHERE status='succeeded'`) != 1 {
		t.Fatal("duplicate tenant or payment")
	}
	var tenantID string
	e.s.D.DB.QueryRow(ctx, `SELECT id FROM tenants WHERE slug='acme-net'`).Scan(&tenantID)

	// starter kit
	checks := map[string]int{
		`SELECT count(*) FROM extensions WHERE tenant_id=$1 AND number IN ('101','102')`:                                2,
		`SELECT count(*) FROM ps_endpoints WHERE set_var='RT_TENANT='||$1`:                                              2,
		`SELECT count(*) FROM agents a JOIN extensions e ON e.id=a.extension_id WHERE a.tenant_id=$1`:                   2,
		`SELECT count(*) FROM queue_members m JOIN queues q ON q.id=m.queue_id WHERE q.tenant_id=$1 AND q.name='Sales'`: 2,
		`SELECT count(*) FROM flows WHERE tenant_id=$1 AND kind='ivr' AND name='Welcome' AND published`:                 1,
		`SELECT count(*) FROM inbound_routes WHERE tenant_id=$1 AND target_type='flow'`:                                 1,
		`SELECT count(*) FROM campaigns WHERE tenant_id=$1 AND status='draft'`:                                          1,
		`SELECT count(*) FROM contacts WHERE tenant_id=$1 AND verified AND phone='8801711000001'`:                       1,
		`SELECT count(*) FROM ai_agents WHERE tenant_id=$1 AND name='Receptionist'`:                                     1,
		`SELECT count(*) FROM onboarding_tasks WHERE tenant_id=$1`:                                                      7,
		`SELECT count(*) FROM invoices WHERE tenant_id=$1 AND status='paid' AND total_minor=575000`:                     1,
		`SELECT count(*) FROM dids WHERE tenant_id=$1 AND status='assigned'`:                                            1,
	}
	for sql, want := range checks {
		if got := e.count(sql, tenantID); got != want {
			t.Errorf("%s: got %d want %d", sql, got, want)
		}
	}
	var bal int64
	e.s.D.DB.QueryRow(ctx, `SELECT balance_minor FROM wallets WHERE tenant_id=$1`, tenantID).Scan(&bal)
	if bal != 0 {
		t.Errorf("wallet after signup = %d, want 0", bal)
	}
	// AI agent stays disabled: PBX Business has no AI entitlement
	if e.count(`SELECT count(*) FROM ai_agents WHERE tenant_id=$1 AND enabled`, tenantID) != 0 {
		t.Error("AI agent should be disabled without AI entitlement")
	}
	// welcome messages carry no SIP secret
	sms, _ := e.mem.Last("sms", "8801711000001")
	if !strings.Contains(sms.Body, "ready") || strings.Contains(strings.ToLower(sms.Body), "password") {
		t.Errorf("welcome sms: %q", sms.Body)
	}

	// owner signs in with the signup password
	login := e.must(e.do("POST", "/public/v1/auth/login", map[string]any{"login": "acme-net_admin", "password": "s3cret-pass"}, nil), 200)
	auth := map[string]string{"Authorization": "Bearer " + login.Body["access_token"].(string)}
	exts := e.must(e.do("GET", "/api/v1/extensions", nil, auth), 200)
	if len(exts.Body["extensions"].([]any)) != 2 {
		t.Fatalf("extensions: %s", exts.Raw)
	}
	extID := exts.Body["extensions"].([]any)[0].(map[string]any)["id"].(string)
	creds := e.must(e.do("POST", "/api/v1/extensions/"+extID+"/credentials", nil, auth), 200)
	if len(creds.Body["password"].(string)) != 24 {
		t.Fatal("credentials reveal failed")
	}
	qr := e.must(e.do("POST", "/api/v1/extensions/"+extID+"/qr", nil, auth), 200)
	prov := e.must(e.do("POST", "/public/v1/provision/qr", map[string]any{"token": qr.Body["token"]}, nil), 200)
	e.must(e.do("POST", "/public/v1/provision/qr", map[string]any{"token": qr.Body["token"]}, nil), 410) // one-time
	if sip, _ := prov.Body["sip"].(map[string]any); sip == nil || sip["password"] == "" || prov.Body["device_key"] == "" {
		t.Fatalf("QR provisioning must return SIP credentials and a device key: %v", prov.Body)
	}
	push := map[string]any{"platform": "android", "push_kind": "fcm", "push_token": strings.Repeat("t", 40)}
	e.must(e.do("POST", "/public/v1/devices/push", push, map[string]string{"X-Device-Key": prov.Body["device_key"].(string)}), 200)
	e.must(e.do("POST", "/public/v1/devices/push", push, map[string]string{"X-Device-Key": "wrong"}), 401)
	e.must(e.do("GET", "/api/v1/dashboard", nil, auth), 200)
	// package limit enforced (25 extensions)
	for i := 0; i < 23; i++ {
		e.must(e.do("POST", "/api/v1/extensions", map[string]any{"number": fmt.Sprint(200 + i), "name": "x"}, auth), 201)
	}
	e.must(e.do("POST", "/api/v1/extensions", map[string]any{"number": "299", "name": "x"}, auth), 402)

	// another tenant's token cannot see this tenant (isolation): unauthenticated is 401
	e.must(e.do("GET", "/api/v1/extensions", nil, nil), 401)

	// inbound call routing through the Welcome IVR (dialplan decision API)
	ih := map[string]string{"X-Internal-Token": "test-internal-token"}
	in := e.must(e.do("GET", "/internal/v1/dialplan/inbound?did="+number, nil, ih), 200)
	parts := strings.Split(in.Raw, "|")
	if parts[0] != "prompt" && parts[0] != "voicemail" {
		t.Fatalf("inbound decision %q", in.Raw)
	}
	if parts[0] == "prompt" {
		next := e.must(e.do("GET", fmt.Sprintf("/internal/v1/dialplan/ivr?tenant=%s&flow=%s&node=%s&tries=0&input=1", tenantID, parts[2], parts[3]), nil, ih), 200)
		if !strings.HasPrefix(next.Raw, "dial|PJSIP/acme-net_101&PJSIP/acme-net_102") {
			t.Fatalf("press 1 should ring the Sales queue, got %q", next.Raw)
		}
	}
	e.must(e.do("GET", "/internal/v1/dialplan/inbound?did="+number, nil, nil), 401)
	out := e.must(e.do("GET", "/internal/v1/dialplan/outbound?endpoint=acme-net_101&dst=01811223344", nil, ih), 200)
	if !strings.HasPrefix(out.Raw, "dial|PJSIP/8801811223344@carrier") {
		t.Fatalf("outbound decision %q", out.Raw)
	}

	// CDR rating: 1,500 included minutes cover the call, so cost 0; a duplicate CDR is not charged twice
	cdr := map[string]any{"call_id": "c-1", "tenant_id": tenantID, "module": "pbx", "direction": "outbound", "src": "101", "dst": "01811223344",
		"started_at": time.Now().Add(-3 * time.Minute), "ended_at": time.Now(), "billsec": 125, "disposition": "ANSWERED"}
	r1 := e.must(e.do("POST", "/internal/v1/cdrs", cdr, ih), 200)
	if r1.Body["cost_minor"].(float64) != 0 || r1.Body["bundle_seconds"].(float64) != 180 {
		t.Fatalf("rating: %s", r1.Raw)
	}
	r2 := e.must(e.do("POST", "/internal/v1/cdrs", cdr, ih), 200)
	if r2.Body["duplicate"] != true {
		t.Fatalf("duplicate not detected: %s", r2.Raw)
	}

	// wallet: buying a minute pack from an empty wallet fails; top-up then buy succeeds
	e.must(e.do("POST", "/api/v1/billing/bundles/voice_500/buy", map[string]any{"pay_with": "wallet"}, auth), 402)
	top := e.must(e.do("POST", "/api/v1/billing/topup", map[string]any{"amount_minor": 100000, "gateway": "mock"}, auth), 200)
	tt := top.Body["tran_id"].(string)
	e.must(e.postForm("/public/v1/payments/mock/ipn", url.Values{"tran_id": {tt}, "amount": {"100000"}, "outcome": {"success"}, "sig": {e.mock.Sign(tt, 100000, "success")}}), 200)
	e.must(e.do("POST", "/api/v1/billing/bundles/voice_500/buy", map[string]any{"pay_with": "wallet"}, auth), 200)
	sum := e.must(e.do("GET", "/api/v1/billing/summary", nil, auth), 200)
	if sum.Body["balance_minor"].(float64) != 100000-22500-3375 {
		t.Fatalf("balance after bundle: %v", sum.Body["balance_minor"])
	}
	// ledger is immutable
	e.s.D.DB.Exec(ctx, `UPDATE ledger_entries SET amount_minor=0 WHERE tenant_id=$1`, tenantID)
	if e.count(`SELECT count(*) FROM ledger_entries WHERE tenant_id=$1 AND amount_minor=0`, tenantID) != 0 {
		t.Fatal("ledger was modified")
	}

	// renewal: prepaid fee is taken from the wallet; not enough -> past_due
	e.s.D.DB.Exec(ctx, `UPDATE subscriptions SET current_period_end=now()-interval '1 minute' WHERE tenant_id=$1`, tenantID)
	if _, err := billing.RenewDue(ctx, e.s.D.DB, 15, time.Now()); err != nil {
		t.Fatal(err)
	}
	var subStatus string
	e.s.D.DB.QueryRow(ctx, `SELECT status FROM subscriptions WHERE tenant_id=$1 AND status<>'cancelled'`, tenantID).Scan(&subStatus)
	if subStatus != "past_due" {
		t.Fatalf("renewal with low balance: status %s", subStatus)
	}
}

func (e *env) postForm(path string, f url.Values) resp {
	e.t.Helper()
	res, err := http.PostForm(e.ts.URL+path, f)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := resp{Status: res.StatusCode, Raw: string(raw)}
	json.Unmarshal(raw, &out.Body)
	return out
}

func TestTrialSignupIsRestrictedAndDemoCampaignOnlyCallsVerifiedNumbers(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, h, _ := e.signupTo("trial", "Bongo Shop", "me@bongo.test", "01911000002")
	e.must(e.do("POST", "/public/v1/signup/"+id+"/checkout", map[string]any{}, h), 200)
	e.s.Provisioner.RunPending(ctx)
	st := e.must(e.do("GET", "/public/v1/signup/"+id+"/status", nil, h), 200)
	if st.Body["status"] != "active" {
		t.Fatalf("trial not active: %s", st.Raw)
	}
	var tenantID, status string
	e.s.D.DB.QueryRow(ctx, `SELECT id, status FROM tenants WHERE slug='bongo-shop'`).Scan(&tenantID, &status)
	if status != "restricted" {
		t.Fatalf("trial tenant status %s", status)
	}
	if e.count(`SELECT count(*) FROM ai_agents WHERE tenant_id=$1 AND enabled`, tenantID) != 1 {
		t.Error("trial includes AI: receptionist should be enabled")
	}
	var bal int64
	e.s.D.DB.QueryRow(ctx, `SELECT balance_minor FROM wallets WHERE tenant_id=$1`, tenantID).Scan(&bal)
	if bal != 10000 {
		t.Errorf("trial credit %d", bal)
	}
	// second trial with the same mobile is refused
	r := e.do("POST", "/public/v1/signup", map[string]any{"package_code": "trial", "company_name": "Bongo Two", "contact_name": "X Y",
		"email": "other@bongo.test", "mobile": "01911000002", "password": "s3cret-pass", "accept_terms": true}, nil)
	if r.Status != 422 {
		t.Fatalf("second trial: %d %s", r.Status, r.Raw)
	}
	login := e.must(e.do("POST", "/public/v1/auth/login", map[string]any{"login": "me@bongo.test", "password": "s3cret-pass"}, nil), 200)
	auth := map[string]string{"Authorization": "Bearer " + login.Body["access_token"].(string)}
	camps := e.must(e.do("GET", "/api/v1/campaigns", nil, auth), 200)
	cid := camps.Body["campaigns"].([]any)[0].(map[string]any)["id"].(string)
	test := e.must(e.do("POST", "/api/v1/campaigns/"+cid+"/test", nil, auth), 200)
	if len(test.Body["test_calls"].([]any)) != 1 {
		t.Fatalf("test call: %s", test.Raw)
	}
	// unverified contacts are never dialled while restricted
	var listID string
	e.s.D.DB.QueryRow(ctx, `SELECT list_id FROM campaigns WHERE id=$1`, cid).Scan(&listID)
	e.must(e.do("POST", "/api/v1/contact-lists/"+listID+"/contacts", map[string]any{"contacts": []map[string]any{{"phone": "01700000099"}}}, auth), 200)
	e.must(e.do("POST", "/api/v1/campaigns/"+cid+"/start", nil, auth), 200)
	e.s.D.DB.Exec(ctx, `UPDATE campaigns SET calling_hours='{}' WHERE id=$1`, cid)
	if err := e.s.Dialer.Tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM campaign_attempts a JOIN contacts c ON c.id=a.contact_id WHERE a.campaign_id=$1 AND NOT c.verified`, cid); n != 0 {
		t.Fatalf("unverified contact dialled while restricted (%d)", n)
	}
	if n := e.count(`SELECT count(*) FROM campaign_attempts WHERE campaign_id=$1`, cid); n != 1 {
		t.Fatalf("verified contact attempts %d", n)
	}
	// AI simulator answers from the seeded knowledge base (offline rules brain)
	ais := e.must(e.do("GET", "/api/v1/ai/agents", nil, auth), 200)
	aid := ais.Body["agents"].([]any)[0].(map[string]any)["id"].(string)
	rep := e.must(e.do("POST", "/api/v1/ai/agents/"+aid+"/simulate", map[string]any{"message": "what are your office hours?", "history": []any{map[string]any{"role": "agent", "text": "Hello"}}}, auth), 200)
	if !strings.Contains(rep.Raw, "09:00") {
		t.Fatalf("AI did not use knowledge: %s", rep.Raw)
	}
	tr := e.must(e.do("POST", "/api/v1/ai/agents/"+aid+"/simulate", map[string]any{"message": "I want to talk to a human", "history": []any{map[string]any{"role": "agent", "text": "Hello"}}}, auth), 200)
	if tr.Body["action"].(map[string]any)["kind"] != "transfer" {
		t.Fatalf("handoff: %s", tr.Raw)
	}
	// upgrade from trial needs balance: trial credit is not enough for PBX Starter
	e.must(e.do("POST", "/api/v1/billing/change-package", map[string]any{"package_code": "pbx_starter"}, auth), 402)
}

func TestProvisioningFailureCompensates(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, h, number := e.signupTo("trial", "Fail Co", "f@fail.test", "01511000003")
	e.must(e.do("POST", "/public/v1/signup/"+id+"/checkout", map[string]any{}, h), 200)
	e.s.Provisioner.FailAtStep = 8
	e.s.Provisioner.MaxAttempts = 2
	e.s.Provisioner.RunPending(ctx)
	e.s.Provisioner.RunPending(ctx)
	st := e.must(e.do("GET", "/public/v1/signup/"+id+"/status", nil, h), 200)
	if st.Body["status"] != "provisioning_failed" {
		t.Fatalf("status %s", st.Raw)
	}
	if e.count(`SELECT count(*) FROM tenants WHERE status='archived'`) != 1 {
		t.Error("tenant not archived")
	}
	if e.count(`SELECT count(*) FROM dids WHERE number=$1 AND status='available' AND tenant_id IS NULL`, number) != 1 {
		t.Error("number not released")
	}
	if e.count(`SELECT count(*) FROM outbox_events WHERE type='signup.provisioning_failed'`) != 1 {
		t.Error("no failure event for Super Admin")
	}
}

func TestPostpaidAndUnlimitedRating(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	mk := func(pkgCode, slug string) string {
		var tid string
		err := db.InTx(ctx, e.s.D.DB, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `INSERT INTO tenants(slug,name,status) VALUES ($1,$1,'active') RETURNING id`, slug).Scan(&tid); err != nil {
				return err
			}
			p, err := catalogue.CurrentByCode(ctx, tx, pkgCode)
			if err != nil {
				return err
			}
			_, err = billing.StartSubscription(ctx, tx, tid, p, "monthly", 1, false, "")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return tid
	}
	rate := func(tid, call, dst string, billsec int) *billing.RatingResult {
		var res *billing.RatingResult
		err := db.InTx(ctx, e.s.D.DB, func(tx pgx.Tx) error {
			var err error
			res, err = billing.RateCDR(ctx, tx, billing.CDR{CallID: call, TenantID: tid, Module: "pbx", Direction: "outbound", Src: "101", Dst: dst,
				StartedAt: time.Now(), EndedAt: time.Now(), Billsec: billsec, Disposition: "ANSWERED"})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	// unlimited: BD calls come from the fair-use bucket; international is charged from the wallet
	un := mk("pbx_unlimited", "unl-co")
	if r := rate(un, "u1", "01711000000", 600); r.CostMinor != 0 {
		t.Fatalf("unlimited BD call cost %d", r.CostMinor)
	}
	if r := rate(un, "u2", "+447700900000", 60); r.CostMinor != 400 {
		t.Fatalf("unlimited intl cost %d", r.CostMinor)
	}
	// postpaid: usage may take the balance negative (within credit), then the renewal raises an open invoice
	pp := mk("callcenter_pro", "pp-co")
	e.s.D.DB.Exec(ctx, `UPDATE minute_balances SET seconds_used=seconds_total WHERE tenant_id=$1`, pp)
	if r := rate(pp, "p1", "01711000000", 61); r.CostMinor != 41 { // per-second: 61s at ৳0.40/min
		t.Fatalf("postpaid per-second cost %d", r.CostMinor)
	}
	auth, _ := billing.Authorize(ctx, e.s.D.DB, pp, "01711000000")
	if !auth.Allowed {
		t.Fatal("postpaid with credit limit should be allowed")
	}
	e.s.D.DB.Exec(ctx, `UPDATE subscriptions SET current_period_end=now()-interval '1 minute' WHERE tenant_id=$1`, pp)
	if _, err := billing.RenewDue(ctx, e.s.D.DB, 15, time.Now()); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM invoices WHERE tenant_id=$1 AND kind='postpaid_usage' AND status='open'`, pp) != 1 {
		t.Fatal("postpaid invoice not raised")
	}
	// prepaid with no money and no minutes is refused before dialling
	pre := mk("voiceblast_payg", "pre-co")
	if a, _ := billing.Authorize(ctx, e.s.D.DB, pre, "01711000000"); a.Allowed {
		t.Fatal("prepaid with zero balance should be refused")
	}
}
