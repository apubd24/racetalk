package security

import (
	"testing"
	"time"
)

func TestJWTRoundTrip(t *testing.T) {
	k := []byte("0123456789abcdef0123456789abcdef")
	tok := SignJWT(k, Claims{Sub: "u1", Role: "tenant_admin", Exp: time.Now().Add(time.Minute).Unix()})
	c, err := ParseJWT(k, tok)
	if err != nil || c.Sub != "u1" {
		t.Fatalf("parse: %v %+v", err, c)
	}
	if _, err := ParseJWT([]byte("another-key-another-key-another-k"), tok); err == nil {
		t.Fatal("expected signature failure")
	}
	exp := SignJWT(k, Claims{Sub: "u1", Exp: time.Now().Add(-time.Second).Unix()})
	if _, err := ParseJWT(k, exp); err == nil {
		t.Fatal("expected expiry failure")
	}
}

func TestSealer(t *testing.T) {
	s, _ := NewSealer([]byte("0123456789abcdef0123456789abcdef"))
	c := s.Seal("secret")
	p, err := s.Open(c)
	if err != nil || p != "secret" {
		t.Fatal(err, p)
	}
	c[len(c)-1] ^= 1
	if _, err := s.Open(c); err == nil {
		t.Fatal("tamper not detected")
	}
}

func TestOTPAndSecret(t *testing.T) {
	if len(RandomDigits(6)) != 6 || len(SIPSecret()) != 24 {
		t.Fatal("bad lengths")
	}
}
