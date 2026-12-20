// Package notify sends SMS and email. The "log" drivers keep messages in memory (local/test) and never leave the host.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/smtp"
	"strings"
	"sync"
	"time"
)

type Message struct {
	Channel string    `json:"channel"`
	To      string    `json:"to"`
	Subject string    `json:"subject,omitempty"`
	Body    string    `json:"body"`
	At      time.Time `json:"at"`
}

type Notifier interface {
	SMS(ctx context.Context, to, text string) error
	Email(ctx context.Context, to, subject, body string) error
}

// Memory is the log driver: it records messages so local dev and tests can read OTPs and links.
type Memory struct {
	mu   sync.Mutex
	Sent []Message
}

func (m *Memory) SMS(_ context.Context, to, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Sent = append(m.Sent, Message{Channel: "sms", To: to, Body: text, At: time.Now()})
	slog.Info("sms (log driver)", "to", mask(to), "len", len(text))
	return nil
}

func (m *Memory) Email(_ context.Context, to, subject, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Sent = append(m.Sent, Message{Channel: "email", To: to, Subject: subject, Body: body, At: time.Now()})
	slog.Info("email (log driver)", "to", mask(to), "subject", subject)
	return nil
}

// Recent returns up to n newest messages (newest first). Used only by the local dev inbox.
func (m *Memory) Recent(n int) []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Message{}
	for i := len(m.Sent) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, m.Sent[i])
	}
	return out
}

// Last returns the latest message on channel to recipient.
func (m *Memory) Last(channel, to string) (Message, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.Sent) - 1; i >= 0; i-- {
		if m.Sent[i].Channel == channel && m.Sent[i].To == to {
			return m.Sent[i], true
		}
	}
	return Message{}, false
}

func mask(s string) string {
	if len(s) <= 4 {
		return "****"
	}
	return strings.Repeat("*", len(s)-4) + s[len(s)-4:]
}

// HTTPSMS posts {"to","text"} JSON to an SMS aggregator bridge (configure SMS_HTTP_URL; auth via the URL or a proxy).
type HTTPSMS struct {
	URL    string
	Client *http.Client
}

// SMTPEmail sends plain-text email via an SMTP relay.
type SMTPEmail struct {
	Addr string
	From string
	Auth smtp.Auth
}

// Composite routes SMS and email to separate drivers.
type Composite struct {
	SMSDriver interface {
		SMS(context.Context, string, string) error
	}
	EmailDriver interface {
		Email(context.Context, string, string, string) error
	}
}

func (c Composite) SMS(ctx context.Context, to, text string) error {
	return c.SMSDriver.SMS(ctx, to, text)
}
func (c Composite) Email(ctx context.Context, to, s, b string) error {
	return c.EmailDriver.Email(ctx, to, s, b)
}

func (h HTTPSMS) SMS(ctx context.Context, to, text string) error {
	body, _ := json.Marshal(map[string]string{"to": to, "text": text})
	req, _ := http.NewRequestWithContext(ctx, "POST", h.URL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	cl := h.Client
	if cl == nil {
		cl = &http.Client{Timeout: 10 * time.Second}
	}
	res, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("sms gateway status %d", res.StatusCode)
	}
	return nil
}

func (s SMTPEmail) Email(_ context.Context, to, subject, body string) error {
	msg := "From: " + s.From + "\r\nTo: " + to + "\r\nSubject: " + subject +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n" + body
	from := s.From
	if i := strings.Index(from, "<"); i >= 0 {
		from = strings.Trim(from[i:], "<>")
	}
	return smtp.SendMail(s.Addr, s.Auth, from, []string{to}, []byte(msg))
}
