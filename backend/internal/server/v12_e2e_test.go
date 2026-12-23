package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/apubd24/racetalk/backend/internal/captcha"
	"github.com/apubd24/racetalk/backend/internal/push"
	"github.com/apubd24/racetalk/backend/internal/security"
)

func signupBody(email, mobile, token string) map[string]any {
	return map[string]any{"package_code": "trial", "company_name": "Robot Check Ltd", "contact_name": "Owner Name",
		"email": email, "mobile": mobile, "password": "s3cret-pass", "language": "en", "accept_terms": true, "captcha_token": token}
}

func TestSignupCaptcha(t *testing.T) {
	e := setup(t)
	adm := e.adminToken()
	// off by default in test: signup works without a token
	if c := e.must(e.do("GET", "/public/v1/captcha", nil, nil), 200); c.Body["provider"] != "off" {
		t.Fatalf("default provider in test: %v", c.Body)
	}
	// built-in proof of work
	e.must(e.do("PUT", "/admin/v1/signup/captcha", map[string]any{"provider": "builtin", "pow_bits": 12}, adm), 200)
	r := e.do("POST", "/public/v1/signup", signupBody("a1@robot.test", "01711000101", ""), nil)
	if r.Status != 422 || !strings.Contains(r.Raw, "captcha") {
		t.Fatalf("missing token must be refused: %d %s", r.Status, r.Raw)
	}
	c := e.must(e.do("GET", "/public/v1/captcha", nil, nil), 200)
	ch := c.Body["challenge"].(string)
	tok := ch + ":" + captcha.Solve(ch, int(c.Body["bits"].(float64)))
	e.must(e.do("POST", "/public/v1/signup", signupBody("a2@robot.test", "01711000102", tok), nil), 201)
	if r := e.do("POST", "/public/v1/signup", signupBody("a3@robot.test", "01711000103", tok), nil); r.Status != 422 {
		t.Fatalf("a solved challenge must work once: %d", r.Status)
	}
	// (the signup endpoint allows 5 attempts an hour per address, so check this one directly)
	c2 := e.must(e.do("GET", "/public/v1/captcha", nil, nil), 200).Body["challenge"].(string)
	if err := e.s.Captcha.Verify(context.Background(), c2+":x", "203.0.113.9"); err == nil {
		t.Fatal("unsolved challenge must fail")
	}
	// hosted provider (Turnstile) verified server-side with the secret
	var gotSecret string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		gotSecret = r.Form.Get("secret")
		if r.Form.Get("response") == "good-token" {
			w.Write([]byte(`{"success":true}`))
			return
		}
		w.Write([]byte(`{"success":false,"error-codes":["invalid-input-response"]}`))
	}))
	defer fake.Close()
	old := captcha.VerifyURLs["turnstile"]
	captcha.VerifyURLs["turnstile"] = fake.URL
	defer func() { captcha.VerifyURLs["turnstile"] = old }()
	e.must(e.do("PUT", "/admin/v1/signup/captcha", map[string]any{"provider": "turnstile", "site_key": "0x4AAA"}, adm), 400) // needs secret
	e.must(e.do("PUT", "/admin/v1/signup/captcha", map[string]any{"provider": "turnstile", "site_key": "0x4AAA", "secret": "ts-secret"}, adm), 200)
	pub := e.must(e.do("GET", "/public/v1/captcha", nil, nil), 200)
	if pub.Body["site_key"] != "0x4AAA" || strings.Contains(pub.Raw, "ts-secret") {
		t.Fatalf("public config: %s", pub.Raw)
	}
	if r := e.do("POST", "/public/v1/signup", signupBody("a5@robot.test", "01711000105", "bad-token"), nil); r.Status != 422 {
		t.Fatalf("bad token: %d", r.Status)
	}
	e.must(e.do("POST", "/public/v1/signup", signupBody("a6@robot.test", "01711000106", "good-token"), nil), 201)
	if gotSecret != "ts-secret" {
		t.Fatal("secret not sent to provider")
	}
	st := e.must(e.do("GET", "/admin/v1/signup/captcha", nil, adm), 200)
	if st.Body["secret_set"] != true || strings.Contains(st.Raw, "ts-secret") {
		t.Fatalf("admin view must not show the secret: %s", st.Raw)
	}
	l := st.Body["last_24h"].(map[string]any)
	if l["passed"].(float64) != 2 || l["blocked"].(float64) < 3 {
		t.Fatalf("counters: %v", l)
	}
}

type fakeSender struct {
	mu   sync.Mutex
	sent []push.Message
	toks []string
}

func (f *fakeSender) Send(_ context.Context, token string, m push.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if token == "dead-token" {
		return push.ErrBadToken
	}
	f.sent = append(f.sent, m)
	f.toks = append(f.toks, token)
	return nil
}

func TestPushWokenCall(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	fcm, apns := &fakeSender{}, &fakeSender{}
	e.s.Push.FCMOverride, e.s.Push.APNsOverride = fcm, apns
	tid, _ := e.tenantWithAdmin("pushco")
	sec := e.s.D.Sealer.Seal("x")
	var ext101, ext102 string
	e.s.D.DB.QueryRow(ctx, `INSERT INTO extensions(tenant_id,number,name,sip_username,secret_enc) VALUES ($1,'101','A','pushco_101',$2) RETURNING id`, tid, sec).Scan(&ext101)
	e.s.D.DB.QueryRow(ctx, `INSERT INTO extensions(tenant_id,number,name,sip_username,secret_enc) VALUES ($1,'102','B','pushco_102',$2) RETURNING id`, tid, sec).Scan(&ext102)
	// 102 has an Android and an iPhone app
	e.s.D.DB.Exec(ctx, `INSERT INTO extension_devices(extension_id,tenant_id,device_key_hash,platform,push_kind,push_token) VALUES
		($1,$2,$3,'android','fcm','fcm-token-1'), ($1,$2,$4,'ios','apns_voip','voip-token-1')`,
		ext102, tid, security.SHA256Hex("dev-key-android"), security.SHA256Hex("dev-key-ios"))
	ih := map[string]string{"X-Internal-Token": "test-internal-token"}

	// 101 calls 102: the dial instruction lists 102 for a wake-up (field 9)
	d := e.must(e.do("GET", "/internal/v1/dialplan/outbound?endpoint=pushco_101&dst=102", nil, ih), 200)
	f := strings.Split(d.Raw, "|")
	if f[0] != "dial" || len(f) != 9 || f[8] != "pushco_102" {
		t.Fatalf("dial instruction: %q", d.Raw)
	}
	// 102 calls 101 (no app): no wake field
	if d := e.must(e.do("GET", "/internal/v1/dialplan/outbound?endpoint=pushco_102&dst=101", nil, ih), 200); strings.Count(d.Raw, "|") >= 8 {
		t.Fatalf("no wake expected: %q", d.Raw)
	}
	w := e.must(e.do("GET", "/internal/v1/push/wake?tenant="+tid+"&users=pushco_102&call=call-1&caller=01711000000", nil, ih), 200)
	if w.Raw != "8" || len(fcm.sent) != 1 || len(apns.sent) != 1 || fcm.sent[0].CallID != "call-1" || fcm.sent[0].Extension != "102" {
		t.Fatalf("wake: %q fcm=%v apns=%v", w.Raw, fcm.sent, apns.sent)
	}
	if r := e.must(e.do("GET", "/internal/v1/push/ready?call=call-1", nil, ih), 200); r.Raw != "0" {
		t.Fatal("not ready before the app registers")
	}
	// iPhone user declines on the call screen; Android app registers over WSS
	e.must(e.do("POST", "/public/v1/devices/call-event", map[string]any{"call_id": "call-1", "event": "declined"}, map[string]string{"X-Device-Key": "dev-key-ios"}), 200)
	e.must(e.do("POST", "/public/v1/devices/call-event", map[string]any{"call_id": "call-1", "event": "declined"}, map[string]string{"X-Device-Key": "wrong"}), 404)
	e.s.D.DB.Exec(ctx, `INSERT INTO ps_contacts(id,uri,expiration_time,user_agent,endpoint) VALUES ('c1','sip:x@y',extract(epoch from now())::bigint+300,'raceTalk-mobile/1.2','pushco_102')`)
	if r := e.must(e.do("GET", "/internal/v1/push/ready?call=call-1", nil, ih), 200); r.Raw != "1" {
		t.Fatal("ready after the app registered")
	}
	// app is open and registered: no push for the next call
	if w := e.must(e.do("GET", "/internal/v1/push/wake?tenant="+tid+"&users=pushco_102&call=call-2", nil, ih), 200); w.Raw != "0" || len(fcm.sent) != 1 {
		t.Fatalf("registered app must not be pushed: %q", w.Raw)
	}
	// a dead token is removed
	e.s.D.DB.Exec(ctx, `DELETE FROM ps_contacts`)
	e.s.D.DB.Exec(ctx, `UPDATE extension_devices SET push_token='dead-token' WHERE push_kind='fcm'`)
	e.must(e.do("GET", "/internal/v1/push/wake?tenant="+tid+"&users=pushco_102&call=call-3", nil, ih), 200)
	var n int
	e.s.D.DB.QueryRow(ctx, `SELECT count(*) FROM extension_devices WHERE push_kind='fcm' AND push_token IS NULL`).Scan(&n)
	if n != 1 {
		t.Fatal("dead token should be cleared")
	}
	e.must(e.do("GET", "/internal/v1/push/wake?users=pushco_102&call=x", nil, nil), 401)
	// Global Admin
	adm := e.adminToken()
	cfg := e.must(e.do("GET", "/admin/v1/push/config", nil, adm), 200)
	if cfg.Body["devices"].(map[string]any)["ios"].(float64) != 1 {
		t.Fatalf("config: %s", cfg.Raw)
	}
	e.must(e.do("PUT", "/admin/v1/push/config", map[string]any{"config": map[string]any{"wait_seconds": 10}, "keys": map[string]string{"push.fcm": "{not json"}}, adm), 400)
	e.must(e.do("PUT", "/admin/v1/push/config", map[string]any{"config": map[string]any{"wait_seconds": 10}}, adm), 200)
	tr := e.must(e.do("POST", "/admin/v1/push/test", map[string]any{"tenant": "pushco", "extension": "102"}, adm), 200)
	if tr.Body["sent"] != true {
		t.Fatalf("test push: %s", tr.Raw)
	}
	if lg := e.must(e.do("GET", "/admin/v1/push/log", nil, adm), 200); len(lg.Body["items"].([]any)) < 4 {
		t.Fatalf("log: %s", lg.Raw)
	}
}
