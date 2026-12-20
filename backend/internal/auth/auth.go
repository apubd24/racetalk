// Package auth handles sign-in, tokens, API keys, set-password links, users and invites.
package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
)

const (
	AccessTTL  = 15 * time.Minute
	RefreshTTL = 30 * 24 * time.Hour
	APIKeyPfx  = "rtk_"
)

type Service struct{ D *app.Deps }

// Authenticate implements httpx.Authenticator for JWTs and API keys (rtk_<prefix>.<secret>).
func (s *Service) Authenticate(ctx context.Context, tok string) (*httpx.Principal, error) {
	if strings.HasPrefix(tok, APIKeyPfx) {
		prefix, secret, ok := strings.Cut(strings.TrimPrefix(tok, APIKeyPfx), ".")
		if !ok {
			return nil, errors.New("bad key")
		}
		var id, tenant, hash, tstatus string
		var scopes []string
		if err := s.D.DB.QueryRow(ctx, `SELECT k.id, k.tenant_id, k.hash, k.scopes, t.status FROM api_keys k JOIN tenants t ON t.id=k.tenant_id
			WHERE k.prefix=$1 AND k.revoked_at IS NULL`, prefix).Scan(&id, &tenant, &hash, &scopes, &tstatus); err != nil {
			return nil, errors.New("unknown key")
		}
		if !security.ConstantTimeEqual(hash, security.SHA256Hex(secret)) || tstatus == "archived" {
			return nil, errors.New("bad key")
		}
		s.D.DB.Exec(ctx, `UPDATE api_keys SET last_used_at=now() WHERE id=$1 AND (last_used_at IS NULL OR last_used_at < now()-interval '1 minute')`, id)
		return &httpx.Principal{UserID: "apikey:" + id, TenantID: tenant, Role: "developer", APIKey: true, Scopes: scopes}, nil
	}
	c, err := security.ParseJWT(s.D.Cfg.JWTSigningKey, tok)
	if err != nil || c.Typ != "access" {
		return nil, errors.New("bad token")
	}
	return &httpx.Principal{UserID: c.Sub, TenantID: c.TenantID, Role: c.Role, Name: c.Name}, nil
}

type Tokens struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	User         UserInfo  `json:"user"`
}

type UserInfo struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Username string  `json:"username"`
	Email    *string `json:"email"`
	Role     string  `json:"role"`
	TenantID *string `json:"tenant_id"`
}

func (s *Service) issue(u UserInfo) Tokens {
	now := time.Now()
	tid := ""
	if u.TenantID != nil {
		tid = *u.TenantID
	}
	exp := now.Add(AccessTTL)
	return Tokens{
		AccessToken:  security.SignJWT(s.D.Cfg.JWTSigningKey, security.Claims{Sub: u.ID, TenantID: tid, Role: u.Role, Name: u.Name, Iat: now.Unix(), Exp: exp.Unix(), Typ: "access"}),
		RefreshToken: security.SignJWT(s.D.Cfg.JWTSigningKey, security.Claims{Sub: u.ID, TenantID: tid, Role: u.Role, Iat: now.Unix(), Exp: now.Add(RefreshTTL).Unix(), Typ: "refresh"}),
		ExpiresAt:    exp,
		User:         u,
	}
}

func (s *Service) userByID(ctx context.Context, id string) (UserInfo, string, error) {
	var u UserInfo
	var status string
	err := s.D.DB.QueryRow(ctx, `SELECT u.id,u.name,u.username,u.email,u.role,u.tenant_id,u.status FROM users u WHERE u.id=$1`, id).
		Scan(&u.ID, &u.Name, &u.Username, &u.Email, &u.Role, &u.TenantID, &status)
	return u, status, err
}

// IssueSetPasswordToken stores a hashed one-time token valid for ttl and returns the plain token.
func IssueSetPasswordToken(ctx context.Context, q db.Querier, userID string, ttl time.Duration) (string, error) {
	tok := security.RandomToken(24)
	_, err := q.Exec(ctx, `UPDATE users SET set_password_token_hash=$2, set_password_expires_at=$3 WHERE id=$1`,
		userID, security.SHA256Hex(tok), time.Now().Add(ttl))
	return tok, err
}

func (s *Service) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	login := httpx.NewRateLimiter(10, time.Minute)
	mux.Handle("POST /public/v1/auth/login", login.Wrap("login", httpx.H(s.login)))
	mux.HandleFunc("POST /public/v1/auth/refresh", httpx.H(s.refresh))
	mux.Handle("POST /public/v1/auth/set-password", login.Wrap("setpw", httpx.H(s.setPassword)))
	mux.Handle("GET /api/v1/users", wrap(httpx.H(s.listUsers)))
	mux.Handle("POST /api/v1/users/invite", wrap(httpx.H(s.invite)))
	mux.Handle("GET /api/v1/api-keys", wrap(httpx.H(s.listKeys)))
	mux.Handle("POST /api/v1/api-keys", wrap(httpx.H(s.createKey)))
	mux.Handle("DELETE /api/v1/api-keys/{id}", wrap(httpx.H(s.revokeKey)))
}

func (s *Service) login(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var id, hash, status string
	err := s.D.DB.QueryRow(r.Context(), `SELECT id, COALESCE(password_hash,''), status FROM users
		WHERE (username=$1 OR lower(email)=lower($1)) AND status<>'disabled' ORDER BY created_at LIMIT 1`, strings.TrimSpace(in.Login)).Scan(&id, &hash, &status)
	if err != nil || !security.CheckPassword(hash, in.Password) || status != "active" {
		return httpx.Err(401, "invalid_credentials", "wrong username or password")
	}
	u, _, err := s.userByID(r.Context(), id)
	if err != nil {
		return err
	}
	s.D.DB.Exec(r.Context(), `UPDATE users SET last_login_at=now() WHERE id=$1`, id)
	s.D.DB.Exec(r.Context(), `INSERT INTO audit_log(tenant_id,actor_id,action,ip) VALUES ($1,$2,'auth.login',$3)`, u.TenantID, id, httpx.ClientIP(r))
	httpx.JSON(w, 200, s.issue(u))
	return nil
}

func (s *Service) refresh(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	c, err := security.ParseJWT(s.D.Cfg.JWTSigningKey, in.RefreshToken)
	if err != nil || c.Typ != "refresh" {
		return httpx.ErrUnauthorized
	}
	u, status, err := s.userByID(r.Context(), c.Sub)
	if err != nil || status != "active" {
		return httpx.ErrUnauthorized
	}
	httpx.JSON(w, 200, s.issue(u))
	return nil
}

func (s *Service) setPassword(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	hash, err := security.HashPassword(in.Password)
	if err != nil {
		return httpx.BadRequest(err.Error())
	}
	var id string
	err = s.D.DB.QueryRow(r.Context(), `UPDATE users SET password_hash=$2, status='active', set_password_token_hash=NULL, set_password_expires_at=NULL
		WHERE set_password_token_hash=$1 AND set_password_expires_at > now() AND status<>'disabled' RETURNING id`,
		security.SHA256Hex(in.Token), hash).Scan(&id)
	if err != nil {
		return httpx.Err(410, "token_invalid", "this link has expired or was already used")
	}
	u, _, err := s.userByID(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, s.issue(u))
	return nil
}

func (s *Service) listUsers(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := s.D.DB.Query(r.Context(), `SELECT id,name,username,email,role,tenant_id FROM users WHERE tenant_id=$1 AND status<>'disabled' ORDER BY name`, t)
	if err != nil {
		return err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (UserInfo, error) {
		var u UserInfo
		err := r.Scan(&u.ID, &u.Name, &u.Username, &u.Email, &u.Role, &u.TenantID)
		return u, err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"users": out})
	return nil
}

var inviteRoles = map[string]bool{"tenant_admin": true, "supervisor": true, "agent": true, "pbx_user": true, "billing": true, "developer": true}

// invite creates (or re-invites) a user and emails a set-password link. agent_id binds the user to an existing agent (e.g. Agent 1).
func (s *Service) invite(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin"); err != nil {
		return err
	}
	var in struct {
		Name    string  `json:"name"`
		Email   string  `json:"email"`
		Role    string  `json:"role"`
		AgentID *string `json:"agent_id"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if !inviteRoles[in.Role] || !strings.Contains(in.Email, "@") {
		return httpx.BadRequest("valid email and role required")
	}
	var slug string
	s.D.DB.QueryRow(r.Context(), `SELECT slug FROM tenants WHERE id=$1`, t).Scan(&slug)
	var tok, uid string
	err = db.InTx(r.Context(), s.D.DB, func(tx pgx.Tx) error {
		if in.AgentID != nil {
			tx.QueryRow(r.Context(), `SELECT user_id FROM agents WHERE id=$1 AND tenant_id=$2`, *in.AgentID, t).Scan(&uid)
		}
		if uid == "" {
			username := slug + "_" + strings.ToLower(strings.Split(in.Email, "@")[0])
			err := tx.QueryRow(r.Context(), `INSERT INTO users(tenant_id,username,email,name,role,status) VALUES ($1,$2,$3,$4,$5,'invited') RETURNING id`,
				t, username+"_"+security.RandomDigits(3), in.Email, in.Name, in.Role).Scan(&uid)
			if db.IsUniqueViolation(err) {
				return httpx.Conflict("a user with this email already exists")
			}
			if err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(r.Context(), `UPDATE users SET email=$2, name=COALESCE(NULLIF($3,''),name) WHERE id=$1`, uid, in.Email, in.Name); err != nil {
				return err
			}
		}
		if in.AgentID != nil {
			if _, err := tx.Exec(r.Context(), `UPDATE agents SET user_id=$1 WHERE id=$2 AND tenant_id=$3`, uid, *in.AgentID, t); err != nil {
				return err
			}
		}
		var err error
		tok, err = IssueSetPasswordToken(r.Context(), tx, uid, 72*time.Hour)
		return err
	})
	if err != nil {
		return err
	}
	link := s.D.Cfg.PublicBaseURL + "/set-password?token=" + tok
	s.D.Notify.Email(r.Context(), in.Email, "You're invited to raceTalk",
		"Hello "+in.Name+",\n\nYou have been invited to raceTalk. Set your password here (valid 72 hours):\n"+link+"\n\nThen install the raceTalk app and scan the QR code shown in the portal.\n")
	httpx.JSON(w, 201, map[string]any{"user_id": uid, "invited": true})
	return nil
}

var keyScopes = map[string]bool{"*": true, "calls:write": true, "calls:read": true, "campaigns:write": true, "campaigns:read": true,
	"otp:send": true, "contacts:write": true, "cdrs:read": true, "pbx:read": true, "pbx:write": true}

func (s *Service) listKeys(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := s.D.DB.Query(r.Context(), `SELECT id,name,prefix,scopes,last_used_at,created_at FROM api_keys WHERE tenant_id=$1 AND revoked_at IS NULL ORDER BY created_at`, t)
	if err != nil {
		return err
	}
	type K struct {
		ID       string     `json:"id"`
		Name     string     `json:"name"`
		Prefix   string     `json:"prefix"`
		Scopes   []string   `json:"scopes"`
		LastUsed *time.Time `json:"last_used_at"`
		Created  time.Time  `json:"created_at"`
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (K, error) {
		var k K
		err := r.Scan(&k.ID, &k.Name, &k.Prefix, &k.Scopes, &k.LastUsed, &k.Created)
		return k, err
	})
	if out == nil {
		out = []K{}
	}
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"api_keys": out})
	return nil
}

func (s *Service) createKey(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin", "developer"); err != nil {
		return err
	}
	if p := httpx.PrincipalFrom(r.Context()); p.APIKey {
		return httpx.ErrForbidden
	}
	var in struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if len(in.Scopes) == 0 {
		return httpx.BadRequest("at least one scope")
	}
	for _, sc := range in.Scopes {
		if !keyScopes[sc] {
			return httpx.BadRequest("unknown scope " + sc)
		}
	}
	prefix := strings.ToLower(security.RandomDigits(4) + security.RandomToken(4))
	prefix = strings.NewReplacer("-", "x", "_", "y").Replace(prefix)
	secret := security.RandomToken(32)
	var id string
	if err := s.D.DB.QueryRow(r.Context(), `INSERT INTO api_keys(tenant_id,name,prefix,hash,scopes) VALUES ($1,$2,$3,$4,$5) RETURNING id`,
		t, in.Name, prefix, security.SHA256Hex(secret), in.Scopes).Scan(&id); err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id, "key": APIKeyPfx + prefix + "." + secret, "note": "shown once; store it securely"})
	return nil
}

func (s *Service) revokeKey(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin", "developer"); err != nil {
		return err
	}
	s.D.DB.Exec(r.Context(), `UPDATE api_keys SET revoked_at=now() WHERE id=$1 AND tenant_id=$2`, r.PathValue("id"), t)
	w.WriteHeader(204)
	return nil
}

// EnsureSuperAdmin creates the platform super admin once (seed). Returns a set-password link token if created.
func EnsureSuperAdmin(ctx context.Context, q db.Querier, email, password string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT id FROM users WHERE role='super_admin' AND tenant_id IS NULL LIMIT 1`).Scan(&id)
	if err == nil {
		return "", nil
	}
	var hash *string
	status := "invited"
	if password != "" {
		h, err := security.HashPassword(password)
		if err != nil {
			return "", err
		}
		hash, status = &h, "active"
	}
	if err := q.QueryRow(ctx, `INSERT INTO users(username,email,name,role,password_hash,status) VALUES ('superadmin',$1,'Super Admin','super_admin',$2,$3) RETURNING id`,
		email, hash, status).Scan(&id); err != nil {
		return "", err
	}
	if password != "" {
		return "", nil
	}
	return IssueSetPasswordToken(ctx, q, id, 24*time.Hour)
}
