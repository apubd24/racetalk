package storage

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type Handler struct {
	S     *Service
	Token string // RT_INTERNAL_TOKEN (media-sync on Asterisk nodes)
}

func (h *Handler) Routes(mux *http.ServeMux, wrap, admin func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /admin/v1/storage/connections", admin(httpx.H(h.list)))
	mux.Handle("POST /admin/v1/storage/connections", admin(httpx.H(h.create)))
	mux.Handle("PATCH /admin/v1/storage/connections/{id}", admin(httpx.H(h.update)))
	mux.Handle("DELETE /admin/v1/storage/connections/{id}", admin(httpx.H(h.remove)))
	mux.Handle("POST /admin/v1/storage/connections/{id}/test", admin(httpx.H(h.test)))
	mux.Handle("GET /admin/v1/storage/assignments", admin(httpx.H(h.assignments)))
	mux.Handle("PUT /admin/v1/storage/assignments/{purpose}", admin(httpx.H(h.assign)))

	mux.Handle("POST /api/v1/branding/logo", wrap(httpx.H(h.uploadLogo)))
	mux.Handle("GET /api/v1/recordings/{cdr}/url", wrap(httpx.H(h.recordingURL)))
	mux.Handle("GET /api/v1/voicemail", wrap(httpx.H(h.voicemails)))
	mux.Handle("GET /api/v1/voicemail/{id}/url", wrap(httpx.H(h.voicemailURL)))
	mux.HandleFunc("GET /public/v1/logos/{tenant}", httpx.H(h.logo))

	mux.HandleFunc("GET /internal/v1/dialplan/record", h.guard(h.recordDecision))
	mux.HandleFunc("POST /internal/v1/storage/uploads", h.guard(h.reserveUpload))
	mux.HandleFunc("POST /internal/v1/storage/uploads/{id}/done", h.guard(h.uploadDone))
}

func (h *Handler) guard(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return httpx.H(func(w http.ResponseWriter, r *http.Request) error {
		tok := r.Header.Get("X-Internal-Token")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		if h.Token == "" || !security.ConstantTimeEqual(tok, h.Token) {
			return httpx.ErrUnauthorized
		}
		return fn(w, r)
	})
}

func (h *Handler) audit(r *http.Request, action, target string) {
	var actor *string
	if p := httpx.PrincipalFrom(r.Context()); p != nil && p.UserID != "" {
		actor = &p.UserID
	}
	h.S.D.DB.Exec(r.Context(), `INSERT INTO audit_log(actor_id,action,target,ip) VALUES ($1,$2,$3,$4)`, actor, action, target, httpx.ClientIP(r))
}

// ---------------------------------------------------------------- admin: connections

type connIn struct {
	Name      *string `json:"name"`
	Provider  *string `json:"provider"`
	Endpoint  *string `json:"endpoint"`
	UseSSL    *bool   `json:"use_ssl"`
	PathStyle *bool   `json:"path_style"`
	Region    *string `json:"region"`
	Bucket    *string `json:"bucket"`
	Prefix    *string `json:"prefix"`
	AccessKey *string `json:"access_key"`
	SecretKey *string `json:"secret_key"`
}

// providerDefaults fills the endpoint/region/style each provider expects when left empty.
func providerDefaults(in *connIn) {
	str := func(p **string, v string) {
		if *p == nil || **p == "" {
			*p = &v
		}
	}
	t, f := true, false
	switch *in.Provider {
	case "aws_s3":
		str(&in.Region, "ap-southeast-1")
		if in.Endpoint == nil || *in.Endpoint == "" {
			e := "s3." + *in.Region + ".amazonaws.com"
			in.Endpoint = &e
		}
		if in.PathStyle == nil {
			in.PathStyle = &f
		}
		in.UseSSL = &t
	case "gcs":
		str(&in.Endpoint, "storage.googleapis.com")
		str(&in.Region, "auto")
		if in.PathStyle == nil {
			in.PathStyle = &t
		}
		in.UseSSL = &t
	default: // rustfs, minio, seaweedfs, s3_compatible: self-hosted, path-style
		str(&in.Region, "us-east-1")
		if in.PathStyle == nil {
			in.PathStyle = &t
		}
	}
	if in.UseSSL == nil {
		in.UseSSL = &t
	}
}

func cleanEndpoint(e string) (string, *bool) {
	e = strings.TrimSpace(e)
	var ssl *bool
	if strings.HasPrefix(e, "https://") {
		t := true
		ssl = &t
	} else if strings.HasPrefix(e, "http://") {
		f := false
		ssl = &f
	}
	e = strings.TrimPrefix(strings.TrimPrefix(e, "https://"), "http://")
	return strings.TrimRight(e, "/"), ssl
}

func (in *connIn) validate(create bool) error {
	if in.Endpoint != nil {
		e, ssl := cleanEndpoint(*in.Endpoint)
		in.Endpoint = &e
		if ssl != nil && in.UseSSL == nil {
			in.UseSSL = ssl
		}
	}
	if create {
		if in.Name == nil || in.Provider == nil || in.Bucket == nil || in.AccessKey == nil || in.SecretKey == nil ||
			*in.Name == "" || *in.Bucket == "" || *in.AccessKey == "" || *in.SecretKey == "" {
			return httpx.BadRequest("name, provider, bucket, access key and secret key are required")
		}
		ok := false
		for _, p := range Providers {
			ok = ok || p == *in.Provider
		}
		if !ok {
			return httpx.BadRequest("provider must be one of " + strings.Join(Providers, ", "))
		}
		providerDefaults(in)
		if *in.Endpoint == "" {
			return httpx.BadRequest("endpoint is required (host:port of your storage)")
		}
	}
	if in.Prefix != nil {
		p := strings.Trim(*in.Prefix, "/")
		in.Prefix = &p
	}
	return nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	c, err := h.S.List(r.Context())
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"connections": c, "providers": Providers, "purposes": Purposes})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var in connIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := in.validate(true); err != nil {
		return err
	}
	var id string
	err := h.S.D.DB.QueryRow(r.Context(), `INSERT INTO storage_connections(name,provider,endpoint,use_ssl,path_style,region,bucket,prefix,access_key,secret)
		VALUES ($1,$2,$3,$4,$5,$6,$7,coalesce($8,''),$9,$10) RETURNING id`, *in.Name, *in.Provider, *in.Endpoint, *in.UseSSL, *in.PathStyle,
		*in.Region, *in.Bucket, in.Prefix, *in.AccessKey, h.S.D.Sealer.Seal(*in.SecretKey)).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "unique") {
			return httpx.Conflict("a connection with this name already exists")
		}
		return err
	}
	h.audit(r, "storage.connection.create", *in.Name)
	// test straight away so the admin sees whether it works
	c, _ := h.S.Get(r.Context(), id)
	terr := h.S.Test(r.Context(), c)
	h.S.SaveTest(r.Context(), id, terr)
	out := map[string]any{"id": id, "ok": terr == nil}
	if terr != nil {
		out["error"] = terr.Error()
	}
	httpx.JSON(w, 201, out)
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var in connIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := in.validate(false); err != nil {
		return err
	}
	var secret []byte
	if in.SecretKey != nil && *in.SecretKey != "" {
		secret = h.S.D.Sealer.Seal(*in.SecretKey)
	}
	tag, err := h.S.D.DB.Exec(r.Context(), `UPDATE storage_connections SET name=coalesce($2,name), endpoint=coalesce($3,endpoint),
		use_ssl=coalesce($4,use_ssl), path_style=coalesce($5,path_style), region=coalesce($6,region), bucket=coalesce($7,bucket),
		prefix=coalesce($8,prefix), access_key=coalesce($9,access_key), secret=coalesce($10,secret), status='untested' WHERE id=$1`,
		r.PathValue("id"), in.Name, in.Endpoint, in.UseSSL, in.PathStyle, in.Region, in.Bucket, in.Prefix, in.AccessKey, secret)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	h.S.Forget(r.PathValue("id"))
	h.audit(r, "storage.connection.update", r.PathValue("id"))
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	var used int
	h.S.D.DB.QueryRow(r.Context(), `SELECT (SELECT count(*) FROM storage_assignments WHERE connection_id=$1) +
		(SELECT count(*) FROM stored_objects WHERE connection_id=$1 AND status<>'deleted')`, r.PathValue("id")).Scan(&used)
	if used > 0 {
		return httpx.Conflict("this connection is assigned or still holds files; reassign first")
	}
	if _, err := h.S.D.DB.Exec(r.Context(), `DELETE FROM storage_connections WHERE id=$1`, r.PathValue("id")); err != nil {
		return err
	}
	h.S.Forget(r.PathValue("id"))
	h.audit(r, "storage.connection.delete", r.PathValue("id"))
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) test(w http.ResponseWriter, r *http.Request) error {
	c, err := h.S.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	h.S.Forget(c.ID)
	terr := h.S.Test(r.Context(), c)
	h.S.SaveTest(r.Context(), c.ID, terr)
	out := map[string]any{"ok": terr == nil}
	if terr != nil {
		out["error"] = terr.Error()
	}
	httpx.JSON(w, 200, out)
	return nil
}

// ---------------------------------------------------------------- admin: assignments

func (h *Handler) assignments(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.S.D.DB.Query(r.Context(), `SELECT a.purpose, a.tenant_id::text, coalesce(t.name,''), a.connection_id::text, c.name
		FROM storage_assignments a JOIN storage_connections c ON c.id=a.connection_id LEFT JOIN tenants t ON t.id=a.tenant_id
		ORDER BY a.purpose, a.tenant_id NULLS FIRST`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type asg struct {
		Purpose      string  `json:"purpose"`
		TenantID     *string `json:"tenant_id"`
		TenantName   string  `json:"tenant_name"`
		ConnectionID string  `json:"connection_id"`
		Connection   string  `json:"connection"`
	}
	out := []asg{}
	for rows.Next() {
		var a asg
		if err := rows.Scan(&a.Purpose, &a.TenantID, &a.TenantName, &a.ConnectionID, &a.Connection); err != nil {
			return err
		}
		out = append(out, a)
	}
	httpx.JSON(w, 200, map[string]any{"assignments": out, "purposes": Purposes})
	return nil
}

// assign sets (or with connection_id "" clears) the bucket for a purpose, platform-wide or for one tenant.
func (h *Handler) assign(w http.ResponseWriter, r *http.Request) error {
	purpose := r.PathValue("purpose")
	ok := false
	for _, p := range Purposes {
		ok = ok || p == purpose
	}
	if !ok {
		return httpx.ErrNotFound
	}
	var in struct {
		ConnectionID string  `json:"connection_id"`
		TenantID     *string `json:"tenant_id"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if in.TenantID != nil && *in.TenantID == "" {
		in.TenantID = nil
	}
	ctx := r.Context()
	if in.ConnectionID == "" {
		_, err := h.S.D.DB.Exec(ctx, `DELETE FROM storage_assignments WHERE purpose=$1 AND tenant_id IS NOT DISTINCT FROM $2`, purpose, in.TenantID)
		if err != nil {
			return err
		}
	} else {
		var st string
		if err := h.S.D.DB.QueryRow(ctx, `SELECT status FROM storage_connections WHERE id=$1`, in.ConnectionID).Scan(&st); err != nil {
			return httpx.BadRequest("unknown connection")
		}
		if st != "ok" {
			return httpx.Unprocessable("not_tested", "test the connection successfully before assigning it")
		}
		_, err := h.S.D.DB.Exec(ctx, `INSERT INTO storage_assignments(purpose,tenant_id,connection_id) VALUES ($1,$2,$3)
			ON CONFLICT (purpose, coalesce(tenant_id, '00000000-0000-0000-0000-000000000000'::uuid)) DO UPDATE SET connection_id=EXCLUDED.connection_id`,
			purpose, in.TenantID, in.ConnectionID)
		if err != nil {
			return err
		}
	}
	h.audit(r, "storage.assign."+purpose, in.ConnectionID)
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// ---------------------------------------------------------------- tenant

var logoTypes = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}

func (h *Handler) uploadLogo(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin"); err != nil {
		return err
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20+4096)
	f, hdr, err := r.FormFile("file")
	if err != nil {
		return httpx.BadRequest("send the logo as multipart field 'file' (PNG, JPEG or WebP, up to 2 MB)")
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	ctype := http.DetectContentType(head[:n])
	ext, ok := logoTypes[ctype]
	if !ok {
		return httpx.BadRequest("logo must be PNG, JPEG or WebP")
	}
	body := io.MultiReader(strings.NewReader(string(head[:n])), f)
	id, err := h.S.Put(r.Context(), &t, "logos", "logo"+ext, ctype, body, hdr.Size)
	if err != nil {
		return err
	}
	var old *string
	h.S.D.DB.QueryRow(r.Context(), `SELECT logo_object_id::text FROM tenants WHERE id=$1`, t).Scan(&old)
	if _, err := h.S.D.DB.Exec(r.Context(), `UPDATE tenants SET logo_object_id=$2 WHERE id=$1`, t, id); err != nil {
		return err
	}
	if old != nil {
		h.S.Delete(r.Context(), *old)
	}
	httpx.JSON(w, 201, map[string]any{"object_id": id, "url": "/public/v1/logos/" + t})
	return nil
}

// logo serves a tenant logo (used in the portal header and the mobile app).
func (h *Handler) logo(w http.ResponseWriter, r *http.Request) error {
	var id string
	if err := h.S.D.DB.QueryRow(r.Context(), `SELECT logo_object_id::text FROM tenants WHERE id::text=$1 AND logo_object_id IS NOT NULL`,
		r.PathValue("tenant")).Scan(&id); err != nil {
		return httpx.ErrNotFound
	}
	rc, ctype, err := h.S.Open(r.Context(), id)
	if err != nil {
		return err
	}
	defer rc.Close()
	if _, ok := logoTypes[ctype]; !ok {
		return httpx.ErrNotFound
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, err = io.Copy(w, rc)
	return err
}

func (h *Handler) recordingURL(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var obj *string
	var callID string
	if err := h.S.D.DB.QueryRow(r.Context(), `SELECT recording_object_id::text, call_id FROM cdrs WHERE id=$1 AND tenant_id=$2`,
		r.PathValue("cdr"), t).Scan(&obj, &callID); err != nil || obj == nil {
		return httpx.ErrNotFound
	}
	u, err := h.S.PresignGet(r.Context(), *obj, &t, callID+".wav")
	if err != nil {
		return err
	}
	p := httpx.PrincipalFrom(r.Context())
	h.S.D.DB.Exec(r.Context(), `INSERT INTO audit_log(tenant_id,actor_id,action,target,ip) VALUES ($1,$2,'recording.download',$3,$4)`,
		t, p.UserID, r.PathValue("cdr"), httpx.ClientIP(r))
	httpx.JSON(w, 200, map[string]any{"url": u, "expires_in": 900})
	return nil
}

func (h *Handler) voicemails(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.S.D.DB.Query(r.Context(), `SELECT id, mailbox, caller, duration_s, heard, created_at FROM voicemail_messages
		WHERE tenant_id=$1 ORDER BY created_at DESC LIMIT 200`, t)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, box, caller string
		var dur int
		var heard bool
		var at any
		if err := rows.Scan(&id, &box, &caller, &dur, &heard, &at); err != nil {
			return err
		}
		out = append(out, map[string]any{"id": id, "mailbox": box, "caller": caller, "duration_s": dur, "heard": heard, "created_at": at})
	}
	httpx.JSON(w, 200, map[string]any{"voicemail": out})
	return nil
}

func (h *Handler) voicemailURL(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var obj *string
	if err := h.S.D.DB.QueryRow(r.Context(), `UPDATE voicemail_messages SET heard=true WHERE id=$1 AND tenant_id=$2 RETURNING object_id::text`,
		r.PathValue("id"), t).Scan(&obj); err != nil || obj == nil {
		return httpx.ErrNotFound
	}
	u, err := h.S.PresignGet(r.Context(), *obj, &t, "voicemail.wav")
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"url": u, "expires_in": 900})
	return nil
}

// ---------------------------------------------------------------- internal (Asterisk dialplan, media-sync)

// recordDecision tells the dialplan whether to record a tenant's calls: "1" when the package keeps
// recordings (recording_days > 0) and a recordings bucket is assigned, else "0".
func (h *Handler) recordDecision(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Content-Type", "text/plain")
	tenant := r.URL.Query().Get("tenant")
	days := 0.0
	if p, err := billing.PlanOf(r.Context(), h.S.D.DB, tenant); err == nil {
		days, _ = p.Entitlements["recording_days"].(float64)
	}
	if days <= 0 {
		w.Write([]byte("0"))
		return nil
	}
	if _, err := h.S.Resolve(r.Context(), &tenant, "recordings"); err != nil {
		w.Write([]byte("0"))
		return nil
	}
	w.Write([]byte("1"))
	return nil
}

type uploadIn struct {
	Kind        string `json:"kind"` // recording | voicemail
	TenantID    string `json:"tenant_id"`
	TenantSlug  string `json:"tenant_slug"`
	CallID      string `json:"call_id"`
	Mailbox     string `json:"mailbox"`
	Caller      string `json:"caller"`
	DurationS   int    `json:"duration_s"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
}

func (h *Handler) tenantOf(ctx context.Context, in *uploadIn) error {
	if in.TenantID == "" && in.TenantSlug != "" {
		h.S.D.DB.QueryRow(ctx, `SELECT id::text FROM tenants WHERE slug=$1`, in.TenantSlug).Scan(&in.TenantID)
	}
	if in.TenantID == "" {
		return httpx.BadRequest("unknown tenant")
	}
	var ok bool
	h.S.D.DB.QueryRow(ctx, `SELECT true FROM tenants WHERE id::text=$1`, in.TenantID).Scan(&ok)
	if !ok {
		return httpx.BadRequest("unknown tenant")
	}
	return nil
}

// reserveUpload returns a presigned PUT URL for a recording or voicemail file found on a media node.
func (h *Handler) reserveUpload(w http.ResponseWriter, r *http.Request) error {
	var in uploadIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if in.Kind != "recording" && in.Kind != "voicemail" {
		return httpx.BadRequest("kind must be recording or voicemail")
	}
	if err := h.tenantOf(r.Context(), &in); err != nil {
		return err
	}
	if in.ContentType == "" {
		in.ContentType = "audio/wav"
	}
	purpose := map[string]string{"recording": "recordings", "voicemail": "voicemail"}[in.Kind]
	id, u, err := h.S.PresignPut(r.Context(), &in.TenantID, purpose, in.Filename, in.ContentType)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"object_id": id, "url": u, "content_type": in.ContentType})
	return nil
}

// uploadDone confirms the object and links it: recording -> CDR, voicemail -> new voicemail message.
func (h *Handler) uploadDone(w http.ResponseWriter, r *http.Request) error {
	var in uploadIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := h.tenantOf(r.Context(), &in); err != nil {
		return err
	}
	id := r.PathValue("id")
	size, err := h.S.Confirm(r.Context(), id)
	if err != nil {
		return err
	}
	ctx := r.Context()
	switch in.Kind {
	case "recording":
		// the CDR may arrive after the file; media-sync retries until it is linked
		tag, err := h.S.D.DB.Exec(ctx, `UPDATE cdrs SET recording_object_id=$1::uuid, recording_key=$4 WHERE call_id=$2 AND tenant_id=$3::uuid`, id, in.CallID, in.TenantID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.Err(409, "cdr_pending", "CDR not received yet; retry later")
		}
	case "voicemail":
		if _, err := h.S.D.DB.Exec(ctx, `INSERT INTO voicemail_messages(tenant_id,mailbox,caller,duration_s,object_id) VALUES ($1,$2,$3,$4,$5)`,
			in.TenantID, in.Mailbox, in.Caller, in.DurationS, id); err != nil {
			return err
		}
	}
	httpx.JSON(w, 200, map[string]any{"ok": true, "size_bytes": strconv.FormatInt(size, 10)})
	return nil
}
