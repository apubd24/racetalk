// Package storage keeps files (call recordings, voicemail, logos, images, other files) in the
// operator's own S3-compatible buckets: RustFS, MinIO, SeaweedFS (S3 gateway), AWS S3 and Google
// Cloud Storage (S3 interoperability with HMAC keys). Connections and which bucket holds which kind
// of file are set in the Global Admin console; nothing is stored on the API servers.
//
// Each stored object records the connection it was written to, so changing an assignment later
// only affects new files; old files stay readable from their original bucket.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/httpx"
)

var Providers = []string{"rustfs", "minio", "seaweedfs", "aws_s3", "gcs", "s3_compatible"}

var Purposes = []string{"recordings", "voicemail", "logos", "images", "files", "tts_cache", "exports"}

type Connection struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Provider   string     `json:"provider"`
	Endpoint   string     `json:"endpoint"`
	UseSSL     bool       `json:"use_ssl"`
	PathStyle  bool       `json:"path_style"`
	Region     string     `json:"region"`
	Bucket     string     `json:"bucket"`
	Prefix     string     `json:"prefix"`
	AccessKey  string     `json:"access_key"`
	Status     string     `json:"status"`
	LastError  string     `json:"last_error"`
	LastTestAt *time.Time `json:"last_test_at"`
	Objects    int64      `json:"objects"`
	Bytes      int64      `json:"bytes"`

	secret []byte
}

// Service resolves assignments and talks to the buckets.
type Service struct {
	D *app.Deps
	// Transport overrides the HTTP transport of the S3 client (tests, custom CA bundles).
	Transport http.RoundTripper

	mu      sync.Mutex
	clients map[string]*minio.Client
}

func New(d *app.Deps) *Service { return &Service{D: d, clients: map[string]*minio.Client{}} }

const connCols = `c.id,c.name,c.provider,c.endpoint,c.use_ssl,c.path_style,c.region,c.bucket,c.prefix,c.access_key,c.secret,c.status,c.last_error,c.last_test_at`

func scanConn(row interface{ Scan(...any) error }, c *Connection) error {
	return row.Scan(&c.ID, &c.Name, &c.Provider, &c.Endpoint, &c.UseSSL, &c.PathStyle, &c.Region, &c.Bucket, &c.Prefix, &c.AccessKey,
		&c.secret, &c.Status, &c.LastError, &c.LastTestAt)
}

func (s *Service) Get(ctx context.Context, id string) (*Connection, error) {
	var c Connection
	if err := scanConn(s.D.DB.QueryRow(ctx, `SELECT `+connCols+` FROM storage_connections c WHERE c.id=$1`, id), &c); err != nil {
		return nil, httpx.ErrNotFound
	}
	return &c, nil
}

func (s *Service) List(ctx context.Context) ([]Connection, error) {
	rows, err := s.D.DB.Query(ctx, `SELECT `+connCols+`, coalesce(o.n,0), coalesce(o.b,0) FROM storage_connections c
		LEFT JOIN (SELECT connection_id, count(*) n, sum(size_bytes) b FROM stored_objects WHERE status='stored' GROUP BY 1) o ON o.connection_id=c.id
		ORDER BY c.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		var c Connection
		if err := rows.Scan(&c.ID, &c.Name, &c.Provider, &c.Endpoint, &c.UseSSL, &c.PathStyle, &c.Region, &c.Bucket, &c.Prefix, &c.AccessKey,
			&c.secret, &c.Status, &c.LastError, &c.LastTestAt, &c.Objects, &c.Bytes); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Forget drops a cached client after its connection changed.
func (s *Service) Forget(id string) {
	s.mu.Lock()
	delete(s.clients, id)
	s.mu.Unlock()
}

func (s *Service) client(c *Connection) (*minio.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cl, ok := s.clients[c.ID]; ok && c.ID != "" {
		return cl, nil
	}
	secret, err := s.D.Sealer.Open(c.secret)
	if err != nil {
		return nil, errors.New("cannot unseal the secret key (APP_ENC_KEY changed?)")
	}
	opts := &minio.Options{
		Creds:  credentials.NewStaticV4(c.AccessKey, secret, ""),
		Secure: c.UseSSL,
		Region: c.Region,
	}
	if c.PathStyle {
		opts.BucketLookup = minio.BucketLookupPath
	} else {
		opts.BucketLookup = minio.BucketLookupDNS
	}
	if s.Transport != nil {
		opts.Transport = s.Transport
	}
	cl, err := minio.New(c.Endpoint, opts)
	if err != nil {
		return nil, err
	}
	if c.ID != "" {
		s.clients[c.ID] = cl
	}
	return cl, nil
}

func (c *Connection) key(parts ...string) string {
	return strings.TrimLeft(path.Join(append([]string{c.Prefix}, parts...)...), "/")
}

// Test checks credentials and bucket by writing, reading and deleting a small object.
func (s *Service) Test(ctx context.Context, c *Connection) error {
	cl, err := s.client(c)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ok, err := cl.BucketExists(ctx, c.Bucket)
	if err != nil {
		return fmt.Errorf("bucket check: %w", err)
	}
	if !ok {
		return fmt.Errorf("bucket %q does not exist (create it in your storage first)", c.Bucket)
	}
	k := c.key(".racetalk-test", fmt.Sprintf("%d.txt", time.Now().UnixNano()))
	body := "raceTalk storage test"
	if _, err := cl.PutObject(ctx, c.Bucket, k, strings.NewReader(body), int64(len(body)), minio.PutObjectOptions{ContentType: "text/plain"}); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	obj, err := cl.GetObject(ctx, c.Bucket, k, minio.GetObjectOptions{})
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	got, err := io.ReadAll(obj)
	obj.Close()
	if err != nil || string(got) != body {
		return fmt.Errorf("read back failed: %v", err)
	}
	if err := cl.RemoveObject(ctx, c.Bucket, k, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	return nil
}

// SaveTest stores a test result on the connection.
func (s *Service) SaveTest(ctx context.Context, id string, terr error) {
	st, msg := "ok", ""
	if terr != nil {
		st, msg = "error", terr.Error()
	}
	s.D.DB.Exec(ctx, `UPDATE storage_connections SET status=$2, last_error=$3, last_test_at=now() WHERE id=$1`, id, st, msg)
}

var ErrNoStorage = httpx.Err(503, "no_storage", "no storage bucket is assigned for this kind of file; ask the platform admin")

// Resolve returns the connection for a purpose: the tenant's own assignment first, then the platform default.
func (s *Service) Resolve(ctx context.Context, tenantID *string, purpose string) (*Connection, error) {
	var c Connection
	err := scanConn(s.D.DB.QueryRow(ctx, `SELECT `+connCols+` FROM storage_assignments a JOIN storage_connections c ON c.id=a.connection_id
		WHERE a.purpose=$1 AND (a.tenant_id=$2 OR a.tenant_id IS NULL) ORDER BY a.tenant_id NULLS LAST LIMIT 1`, purpose, tenantID), &c)
	if err != nil {
		return nil, ErrNoStorage
	}
	return &c, nil
}

var safeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func objectKey(c *Connection, tenantID *string, purpose, id, name string) string {
	t := "platform"
	if tenantID != nil {
		t = *tenantID
	}
	name = safeName.ReplaceAllString(path.Base(name), "_")
	if name == "" || name == "." || name == "_" {
		name = "file"
	}
	return c.key(purpose, t, time.Now().UTC().Format("2006/01/02"), id+"-"+name)
}

// Put streams a file into the purpose's bucket and returns the stored object id.
func (s *Service) Put(ctx context.Context, tenantID *string, purpose, name, contentType string, r io.Reader, size int64) (string, error) {
	c, err := s.Resolve(ctx, tenantID, purpose)
	if err != nil {
		return "", err
	}
	cl, err := s.client(c)
	if err != nil {
		return "", err
	}
	var id string
	if err := s.D.DB.QueryRow(ctx, `INSERT INTO stored_objects(tenant_id,purpose,connection_id,object_key,content_type) VALUES ($1,$2,$3,'',$4) RETURNING id`,
		tenantID, purpose, c.ID, contentType).Scan(&id); err != nil {
		return "", err
	}
	k := objectKey(c, tenantID, purpose, id, name)
	info, err := cl.PutObject(ctx, c.Bucket, k, r, size, minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		s.D.DB.Exec(ctx, `DELETE FROM stored_objects WHERE id=$1`, id)
		return "", fmt.Errorf("upload to %s: %w", c.Name, err)
	}
	_, err = s.D.DB.Exec(ctx, `UPDATE stored_objects SET object_key=$2, size_bytes=$3, status='stored' WHERE id=$1`, id, k, info.Size)
	return id, err
}

// PresignPut reserves an object and returns a URL the media node uploads to directly (valid 30 min).
// Media nodes never hold bucket credentials.
func (s *Service) PresignPut(ctx context.Context, tenantID *string, purpose, name, contentType string) (string, string, error) {
	c, err := s.Resolve(ctx, tenantID, purpose)
	if err != nil {
		return "", "", err
	}
	cl, err := s.client(c)
	if err != nil {
		return "", "", err
	}
	var id string
	if err := s.D.DB.QueryRow(ctx, `INSERT INTO stored_objects(tenant_id,purpose,connection_id,object_key,content_type) VALUES ($1,$2,$3,'',$4) RETURNING id`,
		tenantID, purpose, c.ID, contentType).Scan(&id); err != nil {
		return "", "", err
	}
	k := objectKey(c, tenantID, purpose, id, name)
	if _, err := s.D.DB.Exec(ctx, `UPDATE stored_objects SET object_key=$2 WHERE id=$1`, id, k); err != nil {
		return "", "", err
	}
	u, err := cl.PresignedPutObject(ctx, c.Bucket, k, 30*time.Minute)
	if err != nil {
		return "", "", err
	}
	return id, u.String(), nil
}

// Confirm marks a presigned upload done after checking the object really exists.
func (s *Service) Confirm(ctx context.Context, id string) (int64, error) {
	c, k, _, err := s.locate(ctx, id, nil)
	if err != nil {
		return 0, err
	}
	cl, err := s.client(c)
	if err != nil {
		return 0, err
	}
	st, err := cl.StatObject(ctx, c.Bucket, k, minio.StatObjectOptions{})
	if err != nil {
		return 0, httpx.Unprocessable("not_uploaded", "object not found in the bucket")
	}
	_, err = s.D.DB.Exec(ctx, `UPDATE stored_objects SET size_bytes=$2, status='stored' WHERE id=$1`, id, st.Size)
	return st.Size, err
}

// locate finds an object's connection and key; tenantID (when not nil) must own it.
func (s *Service) locate(ctx context.Context, id string, tenantID *string) (*Connection, string, string, error) {
	var connID, key, ctype string
	var owner *string
	if err := s.D.DB.QueryRow(ctx, `SELECT connection_id, object_key, content_type, tenant_id::text FROM stored_objects WHERE id=$1 AND status<>'deleted'`, id).
		Scan(&connID, &key, &ctype, &owner); err != nil {
		return nil, "", "", httpx.ErrNotFound
	}
	if tenantID != nil && (owner == nil || *owner != *tenantID) {
		return nil, "", "", httpx.ErrNotFound
	}
	c, err := s.Get(ctx, connID)
	if err != nil {
		return nil, "", "", err
	}
	return c, key, ctype, nil
}

// PresignGet returns a short-lived (15 min) download link for a tenant's object.
func (s *Service) PresignGet(ctx context.Context, id string, tenantID *string, filename string) (string, error) {
	c, k, _, err := s.locate(ctx, id, tenantID)
	if err != nil {
		return "", err
	}
	cl, err := s.client(c)
	if err != nil {
		return "", err
	}
	params := url.Values{}
	if filename != "" {
		params.Set("response-content-disposition", `attachment; filename="`+safeName.ReplaceAllString(filename, "_")+`"`)
	}
	u, err := cl.PresignedGetObject(ctx, c.Bucket, k, 15*time.Minute, params)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// Open streams an object (used to serve tenant logos through the API).
func (s *Service) Open(ctx context.Context, id string) (io.ReadCloser, string, error) {
	c, k, ctype, err := s.locate(ctx, id, nil)
	if err != nil {
		return nil, "", err
	}
	cl, err := s.client(c)
	if err != nil {
		return nil, "", err
	}
	obj, err := cl.GetObject(ctx, c.Bucket, k, minio.GetObjectOptions{})
	if err != nil {
		return nil, "", err
	}
	return obj, ctype, nil
}

// Delete removes an object from its bucket and marks it deleted.
func (s *Service) Delete(ctx context.Context, id string) error {
	c, k, _, err := s.locate(ctx, id, nil)
	if err != nil {
		return err
	}
	cl, err := s.client(c)
	if err != nil {
		return err
	}
	if err := cl.RemoveObject(ctx, c.Bucket, k, minio.RemoveObjectOptions{}); err != nil {
		return err
	}
	_, err = s.D.DB.Exec(ctx, `UPDATE stored_objects SET status='deleted' WHERE id=$1`, id)
	return err
}
