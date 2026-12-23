package server

// End-to-end tests for the Global Admin platform features: media node pools and call
// distribution, external S3 storage, external ClickHouse, KAM sales report, and a full AI call
// through the AI Media Gateway and the AI Voice Agent Runtime.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"github.com/apubd24/racetalk/backend/internal/ai"
	"github.com/apubd24/racetalk/backend/internal/airuntime"
	"github.com/apubd24/racetalk/backend/internal/auth"
	"github.com/apubd24/racetalk/backend/internal/mediagw"
	"github.com/apubd24/racetalk/backend/internal/mediasync"
	"github.com/apubd24/racetalk/backend/internal/security"
	"github.com/apubd24/racetalk/backend/internal/voiceblast"
)

const itok = "test-internal-token"

func (e *env) adminToken() map[string]string {
	e.t.Helper()
	if _, err := auth.EnsureSuperAdmin(context.Background(), e.s.D.DB, "root@platform.test", "admin-pass-123"); err != nil {
		e.t.Fatal(err)
	}
	r := e.must(e.do("POST", "/public/v1/auth/login", map[string]any{"login": "root@platform.test", "password": "admin-pass-123"}, nil), 200)
	return map[string]string{"Authorization": "Bearer " + r.Body["access_token"].(string)}
}

// tenantWithAdmin creates a tenant and a tenant_admin login directly.
func (e *env) tenantWithAdmin(slug string) (string, map[string]string) {
	e.t.Helper()
	ctx := context.Background()
	var tid string
	if err := e.s.D.DB.QueryRow(ctx, `INSERT INTO tenants(slug,name,status) VALUES ($1,$1,'active') RETURNING id`, slug).Scan(&tid); err != nil {
		e.t.Fatal(err)
	}
	h, _ := security.HashPassword("tenant-pass-123")
	if _, err := e.s.D.DB.Exec(ctx, `INSERT INTO users(tenant_id,username,name,role,password_hash) VALUES ($1,$2,'Owner','tenant_admin',$3)`,
		tid, slug+"_admin", h); err != nil {
		e.t.Fatal(err)
	}
	r := e.must(e.do("POST", "/public/v1/auth/login", map[string]any{"login": slug + "_admin", "password": "tenant-pass-123"}, nil), 200)
	return tid, map[string]string{"Authorization": "Bearer " + r.Body["access_token"].(string)}
}

// fakeARI answers like Asterisk ARI with a fixed number of live channels and records originates.
type fakeARI struct {
	srv        *httptest.Server
	channels   int
	mu         sync.Mutex
	originates int
}

func newFakeARI(t *testing.T, channels int) *fakeARI {
	f := &fakeARI{channels: channels}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "rt" || p != "ari-pass" {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.URL.Path == "/ari/asterisk/info":
			io.WriteString(w, `{"system":{"version":"20.10.0"}}`)
		case r.URL.Path == "/ari/channels" && r.Method == "GET":
			out := make([]map[string]string, f.channels)
			for i := range out {
				out[i] = map[string]string{"id": fmt.Sprint(i)}
			}
			json.NewEncoder(w).Encode(out)
		case r.URL.Path == "/ari/channels" && r.Method == "POST":
			f.mu.Lock()
			f.originates++
			f.mu.Unlock()
			io.WriteString(w, `{"id":"x"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestCallDistributionPoolsAndMonitoring(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	adm := e.adminToken()

	a1, a2, vb := newFakeARI(t, 10), newFakeARI(t, 40), newFakeARI(t, 0)
	mk := func(name, pool, ari string, weight, prio int) string {
		r := e.must(e.do("POST", "/admin/v1/cluster/nodes", map[string]any{"name": name, "pools": []string{pool}, "sip_uri": "sip:" + name + ".test:5060",
			"ari_url": ari, "ari_user": "rt", "ari_password": "ari-pass", "weight": weight, "priority": prio, "max_channels": 100}, adm), 201)
		return r.Body["id"].(string)
	}
	n1 := mk("ast-pbx-01", "pbx", a1.srv.URL, 100, 1)
	mk("ast-pbx-02", "pbx", a2.srv.URL, 300, 1)
	mk("ast-pbx-03", "pbx", "http://127.0.0.1:1", 100, 1) // unreachable
	mk("ast-vb-01", "voiceblast", vb.srv.URL, 100, 1)
	e.must(e.do("POST", "/admin/v1/cluster/nodes", map[string]any{"name": "bad", "pools": []string{"sms"}, "sip_uri": "sip:x"}, adm), 400)

	// two checks: a reachable node is healthy at once; an unreachable new node never becomes healthy
	for i := 0; i < 2; i++ {
		if err := e.s.Cluster.CheckAll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mon := e.must(e.do("GET", "/admin/v1/cluster/monitor", nil, adm), 200)
	health := map[string]bool{}
	chans := map[string]float64{}
	for _, x := range mon.Body["nodes"].([]any) {
		n := x.(map[string]any)
		health[n["name"].(string)] = n["healthy"].(bool)
		chans[n["name"].(string)] = n["active_channels"].(float64)
	}
	if !health["ast-pbx-01"] || !health["ast-pbx-02"] || health["ast-pbx-03"] || chans["ast-pbx-02"] != 40 {
		t.Fatalf("health/load wrong: %v %v", health, chans)
	}

	// weighted policy: ast-pbx-02 (weight 300) takes 3 of every 4 new calls
	pol := map[string]any{"algorithm": "weighted", "high_water_pct": 95, "resume_pct": 85, "max_attempts": 3, "failover_codes": "408,500,503"}
	e.must(e.do("PUT", "/admin/v1/cluster/policies/pbx", pol, adm), 200)
	sim := e.must(e.do("GET", "/admin/v1/cluster/simulate?pool=pbx&calls=40", nil, adm), 200)
	counts := sim.Body["counts"].(map[string]any)
	if counts["ast-pbx-02"].(float64) != 30 || counts["ast-pbx-01"].(float64) != 10 || counts["ast-pbx-03"] != nil {
		t.Fatalf("weighted simulation: %v", counts)
	}
	// least loaded: ast-pbx-01 (10 %) before ast-pbx-02 (40 %)
	pol["algorithm"] = "least_loaded"
	e.must(e.do("PUT", "/admin/v1/cluster/policies/pbx", pol, adm), 200)
	e.s.Cluster.Invalidate()
	sel := e.do("GET", "/internal/v1/route/select?src=edge&token="+itok, nil, nil)
	if sel.Status != 200 || sel.Raw != "sip:ast-pbx-01.test:5060,sip:ast-pbx-02.test:5060" {
		t.Fatalf("kamailio route answer: %d %q", sel.Status, sel.Raw)
	}
	if e.do("GET", "/internal/v1/route/select?src=edge&token=wrong", nil, nil).Status != 401 {
		t.Fatal("route API must need the internal token")
	}
	// draining a node takes it out of new-call routing and out of Kamailio's dispatcher table
	e.must(e.do("POST", "/admin/v1/cluster/nodes/"+n1+"/state", map[string]any{"state": "draining"}, adm), 200)
	if sel := e.do("GET", "/internal/v1/route/select?src=edge&token="+itok, nil, nil); sel.Raw != "sip:ast-pbx-02.test:5060" {
		t.Fatalf("draining node still routed: %q", sel.Raw)
	}
	if n := e.count(`SELECT count(*) FROM kamailio.dispatcher WHERE setid=1`); n != 2 {
		t.Fatalf("dispatcher set 1 should list the 2 active pbx nodes (healthy or not; Kamailio probes too), got %d", n)
	}
	// pools are separate: VoiceBlast calls originate on the VoiceBlast node only
	tid, _ := e.tenantWithAdmin("vb-co")
	if _, err := e.s.Dialer.Orig.Originate(ctx, voiceReq(tid)); err != nil {
		t.Fatal(err)
	}
	if vb.originates != 1 || a1.originates+a2.originates != 0 {
		t.Fatalf("originate went to the wrong pool: vb=%d pbx=%d", vb.originates, a1.originates+a2.originates)
	}
	// the AI pool has no nodes and no fallback pool: no route
	if sel := e.do("GET", "/internal/v1/route/select?pool=ai&token="+itok, nil, nil); sel.Status != 503 {
		t.Fatalf("empty pool must answer 503, got %d", sel.Status)
	}
}

func TestExternalStorageRecordingsAndLogo(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	adm := e.adminToken()
	be := s3mem.New()
	be.CreateBucket("rt-media")
	s3 := httptest.NewServer(gofakes3.New(be).Server())
	defer s3.Close()

	bad := e.must(e.do("POST", "/admin/v1/storage/connections", map[string]any{"name": "wrong-bucket", "provider": "minio",
		"endpoint": s3.URL, "bucket": "nope", "access_key": "ak", "secret_key": "sk"}, adm), 201)
	if bad.Body["ok"].(bool) {
		t.Fatal("missing bucket must fail the connection test")
	}
	e.must(e.do("PUT", "/admin/v1/storage/assignments/recordings", map[string]any{"connection_id": bad.Body["id"]}, adm), 422)

	c := e.must(e.do("POST", "/admin/v1/storage/connections", map[string]any{"name": "rustfs-dc1", "provider": "rustfs",
		"endpoint": s3.URL, "bucket": "rt-media", "prefix": "/racetalk/", "access_key": "ak", "secret_key": "sk"}, adm), 201)
	if !c.Body["ok"].(bool) {
		t.Fatalf("connection test failed: %s", c.Raw)
	}
	cid := c.Body["id"].(string)
	list := e.must(e.do("GET", "/admin/v1/storage/connections", nil, adm), 200)
	if strings.Contains(list.Raw, `"sk"`) || strings.Contains(list.Raw, "secret_key") {
		t.Fatal("secret key must never be returned")
	}
	for _, p := range []string{"recordings", "voicemail", "logos"} {
		e.must(e.do("PUT", "/admin/v1/storage/assignments/"+p, map[string]any{"connection_id": cid}, adm), 200)
	}

	tid, th := e.tenantWithAdmin("store-co")
	// logo upload (PNG) -> served back from the bucket
	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), make([]byte, 64)...)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "logo.png")
	fw.Write(png)
	mw.Close()
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/v1/branding/logo", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", th["Authorization"])
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 201 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("logo upload: %v %s", err, b)
	}
	lg := e.do("GET", "/public/v1/logos/"+tid, nil, nil)
	if lg.Status != 200 || !strings.HasPrefix(lg.Raw, "\x89PNG") {
		t.Fatalf("logo not served from storage: %d", lg.Status)
	}

	// recording: media-sync reserves, uploads with the presigned URL, confirms; the CDR links it
	e.s.D.DB.Exec(ctx, `INSERT INTO cdrs(tenant_id,call_id,direction,src,dst,started_at,ended_at,billsec,disposition)
		VALUES ($1,'call-rec-1','inbound','017','101',now(),now(),30,'ANSWER')`, tid)
	ih := map[string]string{"X-Internal-Token": itok}
	rv := e.must(e.do("POST", "/internal/v1/storage/uploads", map[string]any{"kind": "recording", "tenant_id": tid, "call_id": "call-rec-1",
		"filename": "call-rec-1.wav"}, ih), 200)
	put, _ := http.NewRequest("PUT", rv.Body["url"].(string), strings.NewReader("RIFF-recording-bytes"))
	if r, err := http.DefaultClient.Do(put); err != nil || r.StatusCode != 200 {
		t.Fatalf("presigned PUT: %v", err)
	}
	e.must(e.do("POST", "/internal/v1/storage/uploads/"+rv.Body["object_id"].(string)+"/done", map[string]any{"kind": "recording",
		"tenant_id": tid, "call_id": "call-rec-1"}, ih), 200)
	var cdrID string
	e.s.D.DB.QueryRow(ctx, `SELECT id FROM cdrs WHERE call_id='call-rec-1'`).Scan(&cdrID)
	u := e.must(e.do("GET", "/api/v1/recordings/"+cdrID+"/url", nil, th), 200)
	got, err := http.Get(u.Body["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(got.Body)
	if string(body) != "RIFF-recording-bytes" {
		t.Fatalf("recording download returned %q", body)
	}
	// another tenant cannot fetch it
	_, other := e.tenantWithAdmin("other-co")
	e.must(e.do("GET", "/api/v1/recordings/"+cdrID+"/url", nil, other), 404)
	// media-sync on an Asterisk node: recording + voicemail files go to the bucket
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "rec", tid), 0o755)
	os.WriteFile(filepath.Join(dir, "rec", tid, "call-ms-1.wav"), []byte("RIFF-ms"), 0o644)
	e.s.D.DB.Exec(ctx, `INSERT INTO cdrs(tenant_id,call_id,direction,src,dst,started_at,ended_at,billsec,disposition)
		VALUES ($1,'call-ms-1','inbound','017','101',now(),now(),5,'ANSWER')`, tid)
	inbox := filepath.Join(dir, "vm", "store-co", "101", "INBOX")
	os.MkdirAll(inbox, 0o755)
	os.WriteFile(filepath.Join(inbox, "msg0000.wav"), []byte("RIFF-vm"), 0o644)
	os.WriteFile(filepath.Join(inbox, "msg0000.txt"), []byte("[message]\ncallerid=\"Karim\" <01711000000>\nduration=12\n"), 0o644)
	sy := &mediasync.Syncer{API: e.ts.URL, Token: itok, RecDir: filepath.Join(dir, "rec"), VMDir: filepath.Join(dir, "vm")}
	if n := sy.Once(ctx); n != 2 {
		t.Fatalf("media-sync stored %d files, want 2", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "rec", tid, "call-ms-1.wav")); !os.IsNotExist(err) {
		t.Fatal("recording must be removed from the node after upload")
	}
	if sy.Once(ctx) != 0 {
		t.Fatal("voicemail uploaded twice")
	}
	vm := e.must(e.do("GET", "/api/v1/voicemail", nil, th), 200)
	if l := vm.Body["voicemail"].([]any); len(l) != 1 || l[0].(map[string]any)["duration_s"].(float64) != 12 {
		t.Fatalf("voicemail list: %s", vm.Raw)
	}
	if e.count(`SELECT count(*) FROM cdrs WHERE call_id='call-ms-1' AND recording_object_id IS NOT NULL`) != 1 {
		t.Fatal("media-sync recording not linked to its CDR")
	}

	// recording decision for the dialplan: no package with recording_days -> do not record
	if r := e.do("GET", "/internal/v1/dialplan/record?tenant="+tid+"&token="+itok, nil, nil); r.Raw != "0" {
		t.Fatalf("record decision %q", r.Raw)
	}
}

func TestClickHouseExportAndReports(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	adm := e.adminToken()
	var mu sync.Mutex
	var stmts []string
	ch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ClickHouse-User") != "rt_app" || r.Header.Get("X-ClickHouse-Key") != "ch-pass" {
			w.WriteHeader(516)
			io.WriteString(w, "Authentication failed")
			return
		}
		b, _ := io.ReadAll(r.Body)
		q := r.URL.Query().Get("query")
		mu.Lock()
		stmts = append(stmts, q+"\n"+string(b))
		mu.Unlock()
		switch {
		case strings.Contains(string(b), "version()"):
			io.WriteString(w, "24.8.4.13\n")
		case strings.Contains(string(b), "FROM rt_cdrs"):
			io.WriteString(w, `{"day":"2026-12-23","calls":"1","answered":"1","minutes":1,"revenue_minor":"0"}`+"\n")
		}
	}))
	defer ch.Close()
	c := e.must(e.do("POST", "/admin/v1/clickhouse/connections", map[string]any{"name": "ch-dc1", "urls": []string{"http://127.0.0.1:1", ch.URL},
		"database": "racetalk", "username": "rt_app", "password": "ch-pass", "cluster": "rt_cluster"}, adm), 201)
	if !c.Body["ok"].(bool) || c.Body["version"] != "24.8.4.13" {
		t.Fatalf("clickhouse test: %s", c.Raw)
	}
	id := c.Body["id"].(string)
	e.must(e.do("PATCH", "/admin/v1/clickhouse/connections/"+id, map[string]any{"export_enabled": true}, adm), 422)
	e.must(e.do("POST", "/admin/v1/clickhouse/connections/"+id+"/schema", nil, adm), 200)
	e.must(e.do("PATCH", "/admin/v1/clickhouse/connections/"+id, map[string]any{"export_enabled": true}, adm), 200)
	e.must(e.do("POST", "/admin/v1/clickhouse/connections", map[string]any{"name": "x", "urls": []string{ch.URL}, "database": "a;drop"}, adm), 400)

	tid, _ := e.tenantWithAdmin("ch-co")
	e.s.D.DB.Exec(ctx, `INSERT INTO cdrs(tenant_id,call_id,direction,src,dst,started_at,ended_at,billsec,disposition)
		VALUES ($1,'ch-call-1','outbound','101','01711000000',now(),now(),61,'ANSWER')`, tid)
	if err := e.s.Analytics.ExportOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Analytics.ExportOnce(ctx); err != nil { // cursor: nothing new the second time
		t.Fatal(err)
	}
	mu.Lock()
	inserts := 0
	ddl := ""
	for _, s := range stmts {
		if strings.HasPrefix(s, "INSERT INTO rt_cdrs") {
			inserts++
			if !strings.Contains(s, `"call_id":"ch-call-1"`) || !strings.Contains(s, `"billsec":61`) {
				t.Fatalf("bad CDR row: %s", s)
			}
		}
		if strings.Contains(s, "ON CLUSTER rt_cluster") {
			ddl += s
		}
	}
	mu.Unlock()
	if inserts != 1 {
		t.Fatalf("CDR exported %d times, want once", inserts)
	}
	if !strings.Contains(ddl, "Distributed(rt_cluster, racetalk, rt_cdrs_local") {
		t.Fatal("cluster DDL not sent")
	}
	rep := e.must(e.do("GET", "/admin/v1/analytics/reports/calls_per_day", nil, adm), 200)
	if rep.Body["source"] != "clickhouse:ch-dc1" || len(rep.Body["rows"].([]any)) != 1 {
		t.Fatalf("report did not come from ClickHouse: %s", rep.Raw)
	}
	pg := e.must(e.do("GET", "/admin/v1/analytics/reports/calls_per_day?source=postgres", nil, adm), 200)
	if pg.Body["source"] != "postgres" {
		t.Fatal("postgres fallback report missing")
	}
}

func TestKAMAssignmentAndSalesReport(t *testing.T) {
	e := setup(t)
	adm := e.adminToken()
	// website signups land on the default web KAM (Digital Marketing)
	id, h, _ := e.signupTo("pbx_business", "Web Shop", "web@shop.test", "01711000077")
	q := e.must(e.do("POST", "/public/v1/signup/"+id+"/checkout", map[string]any{"dry_run": true}, h), 200)
	total := int64(q.Body["quote"].(map[string]any)["total_minor"].(float64))
	co := e.must(e.do("POST", "/public/v1/signup/"+id+"/checkout", map[string]any{"gateway": "mock"}, h), 200)
	tran := co.Body["tran_id"].(string)
	e.must(e.postForm("/public/v1/payments/mock/ipn", url.Values{"tran_id": {tran}, "amount": {fmt.Sprint(total)}, "outcome": {"success"},
		"sig": {e.mock.Sign(tran, total, "success")}}), 200)
	e.s.Provisioner.RunPending(context.Background())
	tl := e.must(e.do("GET", "/admin/v1/tenants", nil, adm), 200)
	var tid string
	for _, x := range tl.Body["tenants"].([]any) {
		m := x.(map[string]any)
		if m["name"] == "Web Shop" {
			tid = m["id"].(string)
			if m["kam"] != "Digital Marketing" || m["acquisition_channel"] != "website" {
				t.Fatalf("signup KAM %v channel %v", m["kam"], m["acquisition_channel"])
			}
		}
	}
	if tid == "" {
		t.Fatalf("signup did not create the tenant: %s", tl.Raw)
	}
	k := e.must(e.do("POST", "/admin/v1/kams", map[string]any{"name": "Rahim (Corporate Sales)", "team": "sales"}, adm), 201)
	e.must(e.do("POST", "/admin/v1/tenants/"+tid+"/kam", map[string]any{"kam_id": k.Body["id"], "acquisition_channel": "sales"}, adm), 200)
	rep := e.must(e.do("GET", "/admin/v1/reports/kam-sales", nil, adm), 200)
	found := false
	for _, x := range rep.Body["rows"].([]any) {
		m := x.(map[string]any)
		if m["kam"] == "Rahim (Corporate Sales)" && m["customers"].(float64) == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("KAM report: %s", rep.Raw)
	}
	csv := e.do("GET", "/admin/v1/reports/kam-sales?format=csv", nil, adm)
	if !strings.HasPrefix(csv.Raw, "KAM,Team,Customers") {
		t.Fatalf("csv: %q", csv.Raw[:40])
	}
}

// ---------------------------------------------------------------- AI call end to end

func tone(ms int) []byte {
	n := 8000 * ms / 1000
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		v := int16(3000 * math.Sin(2*math.Pi*440*float64(i)/8000))
		out[i*2], out[i*2+1] = byte(v), byte(v>>8)
	}
	return out
}

func TestAICallThroughGatewayAndRuntime(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	tid, th := e.tenantWithAdmin("ai-co")
	pool := e.s.D.DB
	var ext, agentRow, queue, aiAgent string
	pool.QueryRow(ctx, `INSERT INTO extensions(tenant_id,number,name,sip_username,secret_enc) VALUES ($1,'101','Desk','ai-co_101','\x00') RETURNING id`, tid).Scan(&ext)
	pool.QueryRow(ctx, `INSERT INTO agents(tenant_id,name,extension_id,state) VALUES ($1,'Agent 1',$2,'available') RETURNING id`, tid, ext).Scan(&agentRow)
	pool.QueryRow(ctx, `INSERT INTO queues(tenant_id,name) VALUES ($1,'Sales') RETURNING id`, tid).Scan(&queue)
	pool.Exec(ctx, `INSERT INTO queue_members(queue_id,agent_id) VALUES ($1,$2)`, queue, agentRow)
	if err := pool.QueryRow(ctx, `INSERT INTO ai_agents(tenant_id,name,persona,languages,enabled,status,handoff_queue_id,tools)
		VALUES ($1,'Receptionist','{"company":"AI Co"}',ARRAY['en','bn'],true,'published',$2,ARRAY['transfer_to_queue','faq_lookup']) RETURNING id`,
		tid, queue).Scan(&aiAgent); err != nil {
		t.Fatal(err)
	}
	if _, err := ai.AddKnowledge(ctx, pool, tid, &aiAgent, "Prices", "faq",
		"The Business plan costs 5000 taka per month.\n\nOur office is in Gulshan, Dhaka."); err != nil {
		t.Fatal(err)
	}
	var sid string
	pool.QueryRow(ctx, `INSERT INTO ai_call_sessions(tenant_id,agent_id) VALUES ($1,$2) RETURNING id`, tid, aiAgent).Scan(&sid)

	// runtime with offline providers: scripted STT, tone TTS, rules brain + RAG
	rt := airuntime.New(pool, e.s.D.Sealer, itok)
	set := airuntime.Defaults()
	rt.UseProviders(set, airuntime.Providers{STT: &airuntime.ScriptSTT{Phrases: []string{"what does the business plan cost", "I want to talk to a human"}},
		TTS: airuntime.ToneTTS{}, Name: map[string]string{}})
	rts := httptest.NewServer(rt.Handler())
	defer rts.Close()

	gw := &mediagw.Gateway{Name: "gw-1", Runtime: &mediagw.HTTPRuntime{URLs: []string{rts.URL}, Token: itok}, VAD: mediagw.DefaultVAD(),
		FrameInterval: time.Millisecond}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	gctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go gw.Serve(gctx, ln)

	// play Asterisk: AudioSocket with the session id, then two caller utterances
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	uid, _ := mediagw.ParseUUID(sid)
	mediagw.WriteFrame(c, mediagw.KindUUID, uid)
	hung := make(chan struct{})
	go func() {
		for {
			f, err := mediagw.ReadFrame(c)
			if err != nil || f.Kind == mediagw.KindHangup {
				close(hung)
				return
			}
		}
	}()
	send := func(pcm []byte) {
		for i := 0; i+320 <= len(pcm); i += 320 {
			mediagw.WriteFrame(c, mediagw.KindAudio, pcm[i:i+320])
			time.Sleep(time.Millisecond)
		}
	}
	quiet := make([]byte, 8000*2)             // 1 s
	send(quiet)                               // greeting plays
	send(append(tone(700), quiet[:16000]...)) // question 1
	time.Sleep(300 * time.Millisecond)
	send(append(tone(700), quiet[:16000]...)) // "talk to a human"
	select {
	case <-hung:
	case <-time.After(10 * time.Second):
		t.Fatal("gateway never ended the AI leg")
	}
	time.Sleep(200 * time.Millisecond) // runtime end call

	var status, next string
	var turnsRaw []byte
	pool.QueryRow(ctx, `SELECT status, next_action, turns FROM ai_call_sessions WHERE id=$1`, sid).Scan(&status, &next, &turnsRaw)
	var turns []ai.Turn
	json.Unmarshal(turnsRaw, &turns)
	if status != "transferred" || next != "queue:"+queue {
		t.Fatalf("session status=%s next=%s turns=%s", status, next, turnsRaw)
	}
	if len(turns) != 5 || !strings.Contains(turns[2].Text, "5000 taka") {
		t.Fatalf("RAG answer missing; turns: %s", turnsRaw)
	}
	// the dialplan asks what to do next: ring the hand-off queue
	nx := e.do("GET", "/internal/v1/dialplan/ainext?session="+sid+"&token="+itok, nil, nil)
	if !strings.HasPrefix(nx.Raw, "dial|PJSIP/ai-co_101|") {
		t.Fatalf("ainext: %q", nx.Raw)
	}
	// the tenant sees the transcript
	tr := e.must(e.do("GET", "/api/v1/ai/sessions/"+sid, nil, th), 200)
	if len(tr.Body["turns"].([]any)) != 5 {
		t.Fatalf("transcript: %s", tr.Raw)
	}
	if gw.M.Turns.Load() != 2 {
		t.Fatalf("gateway turns %d", gw.M.Turns.Load())
	}
}

func voiceReq(tid string) voiceblast.CallRequest {
	return voiceblast.CallRequest{TenantID: tid, CampaignID: "c1", ContactID: "k1", To: "01711000000", CallerID: "09610000000",
		Message: json.RawMessage(`{}`), MaxSeconds: 60}
}
