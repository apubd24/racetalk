// Package config loads runtime settings from the environment (/etc/racetalk/racetalk.env in production).
package config

import (
	"encoding/base64"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Env            string // local | test | staging | production
	HTTPAddr       string
	DatabaseURL    string
	JWTSigningKey  []byte
	EncKey         []byte // 32 bytes, AES-256-GCM for SIP secrets and tokens
	PublicBaseURL  string // https://app.<brand>  (portal + signup)
	APIBaseURL     string // https://api.<brand>
	SIPDomain      string // sip.<brand>
	WSSURL         string // wss://ws.<brand>/ws
	VATPercent     int
	OTPTTL         time.Duration
	NumberHoldTTL  time.Duration
	DefaultGateway string // mock | sslcommerz | bkash
	SMSDriver      string // log | http
	SMSHTTPURL     string
	EmailDriver    string // log | smtp
	SMTPAddr       string
	SMTPFrom       string
	SSLCommerz     GatewayCreds
	BKash          GatewayCreds
	SeedDir        string
	WebsiteDir     string
	PortalDir      string
	CORSOrigins    []string
	SignupOpen     bool
	ARIURL         string
	ARIUser        string
	ARIPass        string
}

type GatewayCreds struct {
	StoreID   string
	Password  string
	AppKey    string
	AppSecret string
	Username  string
	Sandbox   bool
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func Load() (*Config, error) {
	c := &Config{
		Env:            env("RT_ENV", "local"),
		HTTPAddr:       env("RT_HTTP_ADDR", ":8080"),
		DatabaseURL:    env("RT_DATABASE_URL", "postgres://rt:rt@localhost:5432/racetalk?sslmode=disable"),
		PublicBaseURL:  strings.TrimRight(env("RT_PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		APIBaseURL:     strings.TrimRight(env("RT_API_BASE_URL", "http://localhost:8080"), "/"),
		SIPDomain:      env("RT_SIP_DOMAIN", "sip.localhost"),
		WSSURL:         env("RT_WSS_URL", "wss://ws.localhost/ws"),
		DefaultGateway: env("RT_PAYMENT_GATEWAY", "mock"),
		SMSDriver:      env("RT_SMS_DRIVER", "log"),
		SMSHTTPURL:     os.Getenv("SMS_HTTP_URL"),
		EmailDriver:    env("RT_EMAIL_DRIVER", "log"),
		SMTPAddr:       os.Getenv("SMTP_ADDR"),
		SMTPFrom:       env("SMTP_FROM", "raceTalk <no-reply@localhost>"),
		SeedDir:        env("RT_SEED_DIR", "../deploy/seed"),
		WebsiteDir:     env("RT_WEBSITE_DIR", "../website"),
		PortalDir:      env("RT_PORTAL_DIR", "../portal/dist"),
		SignupOpen:     env("RT_SIGNUP_OPEN", "true") == "true",
		ARIURL:         os.Getenv("ARI_URL"),
		ARIUser:        os.Getenv("ARI_USER"),
		ARIPass:        os.Getenv("ARI_PASSWORD"),
	}
	c.VATPercent, _ = strconv.Atoi(env("RT_VAT_PERCENT", "15"))
	c.OTPTTL = 5 * time.Minute
	c.NumberHoldTTL = 15 * time.Minute
	if o := os.Getenv("RT_CORS_ORIGINS"); o != "" {
		c.CORSOrigins = strings.Split(o, ",")
	}
	c.SSLCommerz = GatewayCreds{
		StoreID: os.Getenv("PAY_SSLCZ_STORE_ID"), Password: os.Getenv("PAY_SSLCZ_STORE_PASSWORD"),
		Sandbox: env("PAY_SSLCZ_SANDBOX", "true") == "true",
	}
	c.BKash = GatewayCreds{
		AppKey: os.Getenv("PAY_BKASH_APP_KEY"), AppSecret: os.Getenv("PAY_BKASH_APP_SECRET"),
		Username: os.Getenv("PAY_BKASH_USERNAME"), Password: os.Getenv("PAY_BKASH_PASSWORD"),
		Sandbox: env("PAY_BKASH_SANDBOX", "true") == "true",
	}

	jwt := os.Getenv("JWT_SIGNING_KEY")
	enc := os.Getenv("APP_ENC_KEY")
	if c.Env == "local" || c.Env == "test" {
		if jwt == "" {
			jwt = "local-dev-signing-key-change-me-0123456789"
		}
		if enc == "" {
			enc = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
		}
	}
	if len(jwt) < 32 {
		return nil, fmt.Errorf("JWT_SIGNING_KEY must be at least 32 characters")
	}
	c.JWTSigningKey = []byte(jwt)
	k, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(k) != 32 {
		return nil, fmt.Errorf("APP_ENC_KEY must be base64 of 32 bytes")
	}
	c.EncKey = k
	if c.Env == "production" && (c.DefaultGateway == "mock" || c.SMSDriver == "log") {
		return nil, fmt.Errorf("production cannot use the mock payment gateway or the log SMS driver")
	}
	return c, nil
}
