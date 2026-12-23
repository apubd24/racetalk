// Package push wakes the raceTalk mobile app for an incoming call when the app is closed:
// Firebase Cloud Messaging (HTTP v1, high-priority data message) on Android, and Apple PushKit
// VoIP pushes over APNs (token auth, HTTP/2) on iOS. The app then shows the system call screen
// (ConnectionService / CallKit), registers over WSS and receives the INVITE.
//
// A push never carries SIP credentials; only the call id, caller number/name and extension.
package push

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Message is what the app receives.
type Message struct {
	CallID     string `json:"call_id"`
	Caller     string `json:"caller"`
	CallerName string `json:"caller_name"`
	Extension  string `json:"extension"`
	Tenant     string `json:"tenant"`
	SentAt     int64  `json:"sent_at"`
}

func (m Message) data() map[string]string {
	return map[string]string{"type": "incoming_call", "call_id": m.CallID, "caller": m.Caller,
		"caller_name": m.CallerName, "extension": m.Extension, "tenant": m.Tenant, "sent_at": fmt.Sprint(m.SentAt)}
}

// ErrBadToken means the device token is no longer valid and should be removed.
var ErrBadToken = errors.New("device token no longer valid")

type Sender interface {
	Send(ctx context.Context, token string, m Message) error
}

// ---------------------------------------------------------------- FCM (Android)

type serviceAccount struct {
	ProjectID   string `json:"project_id"`
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

type FCM struct {
	ProjectID string
	sa        serviceAccount
	key       *rsa.PrivateKey
	HTTP      *http.Client
	BaseURL   string // https://fcm.googleapis.com (tests replace it)

	mu     sync.Mutex
	token  string
	expiry time.Time
}

// NewFCM takes the Firebase service account JSON (Project settings > Service accounts).
func NewFCM(serviceAccountJSON, projectID string) (*FCM, error) {
	var sa serviceAccount
	if err := json.Unmarshal([]byte(serviceAccountJSON), &sa); err != nil {
		return nil, errors.New("service account is not valid JSON")
	}
	blk, _ := pem.Decode([]byte(sa.PrivateKey))
	if blk == nil {
		return nil, errors.New("service account has no private key")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, errors.New("service account private key cannot be read")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("service account key is not RSA")
	}
	if projectID == "" {
		projectID = sa.ProjectID
	}
	if sa.TokenURI == "" {
		sa.TokenURI = "https://oauth2.googleapis.com/token"
	}
	return &FCM{ProjectID: projectID, sa: sa, key: rk, BaseURL: "https://fcm.googleapis.com",
		HTTP: &http.Client{Timeout: 8 * time.Second}}, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *FCM) accessToken(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.token != "" && time.Until(f.expiry) > time.Minute {
		return f.token, nil
	}
	now := time.Now()
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	cl, _ := json.Marshal(map[string]any{"iss": f.sa.ClientEmail, "scope": "https://www.googleapis.com/auth/firebase.messaging",
		"aud": f.sa.TokenURI, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	unsigned := b64(hdr) + "." + b64(cl)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {unsigned + "." + b64(sig)}}
	req, _ := http.NewRequestWithContext(ctx, "POST", f.sa.TokenURI, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&out) != nil || out.AccessToken == "" {
		return "", fmt.Errorf("google sign-in failed (%d)", resp.StatusCode)
	}
	f.token, f.expiry = out.AccessToken, now.Add(time.Duration(out.ExpiresIn)*time.Second)
	return f.token, nil
}

func (f *FCM) Send(ctx context.Context, token string, m Message) error {
	at, err := f.accessToken(ctx)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"message": map[string]any{
		"token": token, "data": m.data(),
		"android": map[string]any{"priority": "HIGH", "ttl": "30s"},
	}})
	req, _ := http.NewRequestWithContext(ctx, "POST", f.BaseURL+"/v1/projects/"+f.ProjectID+"/messages:send", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+at)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode == 404 || bytes.Contains(b, []byte("UNREGISTERED")) || bytes.Contains(b, []byte("registration token is not a valid")) {
		return ErrBadToken
	}
	return fmt.Errorf("fcm %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
}

// ---------------------------------------------------------------- APNs VoIP (iOS)

type APNs struct {
	TeamID, KeyID, BundleID string
	Production              bool
	key                     *ecdsa.PrivateKey
	HTTP                    *http.Client
	BaseURL                 string // set by NewAPNs from Production; tests replace it

	mu     sync.Mutex
	jwt    string
	issued time.Time
}

// NewAPNs takes the .p8 auth key from Apple Developer > Keys (with APNs enabled).
func NewAPNs(p8, teamID, keyID, bundleID string, production bool) (*APNs, error) {
	blk, _ := pem.Decode([]byte(p8))
	if blk == nil {
		return nil, errors.New("APNs key is not a .p8 PEM file")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, errors.New("APNs key cannot be read")
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("APNs key is not an EC key")
	}
	if teamID == "" || keyID == "" || bundleID == "" {
		return nil, errors.New("APNs needs team id, key id and bundle id")
	}
	base := "https://api.sandbox.push.apple.com"
	if production {
		base = "https://api.push.apple.com"
	}
	// Go's client speaks HTTP/2 to APNs automatically over TLS.
	return &APNs{TeamID: teamID, KeyID: keyID, BundleID: bundleID, Production: production, key: ek,
		HTTP: &http.Client{Timeout: 8 * time.Second}, BaseURL: base}, nil
}

func (a *APNs) token() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.jwt != "" && time.Since(a.issued) < 40*time.Minute {
		return a.jwt, nil
	}
	now := time.Now()
	hdr, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": a.KeyID})
	cl, _ := json.Marshal(map[string]any{"iss": a.TeamID, "iat": now.Unix()})
	unsigned := b64(hdr) + "." + b64(cl)
	sum := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, a.key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	a.jwt, a.issued = unsigned+"."+b64(sig), now
	return a.jwt, nil
}

func (a *APNs) Send(ctx context.Context, token string, m Message) error {
	jwt, err := a.token()
	if err != nil {
		return err
	}
	payload := map[string]any{"aps": map[string]any{}}
	for k, v := range m.data() {
		payload[k] = v
	}
	body, _ := json.Marshal(payload)
	req, _ := http.NewRequestWithContext(ctx, "POST", a.BaseURL+"/3/device/"+token, bytes.NewReader(body))
	req.Header.Set("authorization", "bearer "+jwt)
	req.Header.Set("apns-topic", a.BundleID+".voip")
	req.Header.Set("apns-push-type", "voip")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("apns-expiration", "0")
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		return nil
	}
	var out struct{ Reason string }
	json.NewDecoder(io.LimitReader(resp.Body, 2048)).Decode(&out)
	if resp.StatusCode == 410 || out.Reason == "BadDeviceToken" || out.Reason == "Unregistered" || out.Reason == "DeviceTokenNotForTopic" {
		return ErrBadToken
	}
	return fmt.Errorf("apns %d: %s", resp.StatusCode, out.Reason)
}

// VerifyES256 is used by tests to check APNs tokens.
func VerifyES256(pub *ecdsa.PublicKey, jwt string) bool {
	p := strings.Split(jwt, ".")
	if len(p) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(p[2])
	if err != nil || len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
	return ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}
