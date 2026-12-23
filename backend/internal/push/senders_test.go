package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFCMSendAndBadToken(t *testing.T) {
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(rk)
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			r.ParseForm()
			if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || strings.Count(r.Form.Get("assertion"), ".") != 2 {
				w.WriteHeader(400)
				return
			}
			w.Write([]byte(`{"access_token":"at-1","expires_in":3600}`))
		case strings.HasSuffix(r.URL.Path, "/messages:send"):
			if r.Header.Get("Authorization") != "Bearer at-1" || !strings.Contains(r.URL.Path, "/projects/demo-proj/") {
				w.WriteHeader(401)
				return
			}
			json.NewDecoder(r.Body).Decode(&got)
			if strings.Contains(got["message"].(map[string]any)["token"].(string), "dead") {
				w.WriteHeader(404)
				w.Write([]byte(`{"error":{"status":"NOT_FOUND","details":[{"errorCode":"UNREGISTERED"}]}}`))
				return
			}
			w.Write([]byte(`{"name":"projects/demo-proj/messages/1"}`))
		}
	}))
	defer srv.Close()
	sa, _ := json.Marshal(map[string]string{"project_id": "demo-proj", "client_email": "x@demo.iam", "token_uri": srv.URL + "/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	f, err := NewFCM(string(sa), "")
	if err != nil {
		t.Fatal(err)
	}
	f.BaseURL = srv.URL
	if err := f.Send(context.Background(), "tok-ok", Message{CallID: "c1", Caller: "01711000000", Extension: "101"}); err != nil {
		t.Fatal(err)
	}
	m := got["message"].(map[string]any)
	data := m["data"].(map[string]any)
	if data["type"] != "incoming_call" || data["call_id"] != "c1" || m["android"].(map[string]any)["priority"] != "HIGH" {
		t.Fatalf("payload: %v", got)
	}
	if _, leaked := data["password"]; leaked {
		t.Fatal("push must not carry credentials")
	}
	if err := f.Send(context.Background(), "tok-dead", Message{CallID: "c2"}); !errors.Is(err, ErrBadToken) {
		t.Fatalf("want ErrBadToken, got %v", err)
	}
}

func TestAPNsVoIPPush(t *testing.T) {
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(ek)
	p8 := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwt := strings.TrimPrefix(r.Header.Get("authorization"), "bearer ")
		if !VerifyES256(&ek.PublicKey, jwt) || r.Header.Get("apns-topic") != "com.example.racetalk.voip" || r.Header.Get("apns-push-type") != "voip" {
			w.WriteHeader(403)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/gone") {
			w.WriteHeader(410)
			w.Write([]byte(`{"reason":"Unregistered"}`))
			return
		}
		var p map[string]any
		json.NewDecoder(r.Body).Decode(&p)
		if p["call_id"] != "c9" {
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	a, err := NewAPNs(p8, "TEAM123", "KEY123", "com.example.racetalk", false)
	if err != nil {
		t.Fatal(err)
	}
	a.BaseURL = srv.URL
	if err := a.Send(context.Background(), "abc", Message{CallID: "c9"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Send(context.Background(), "gone", Message{CallID: "c9"}); !errors.Is(err, ErrBadToken) {
		t.Fatalf("want ErrBadToken, got %v", err)
	}
}
