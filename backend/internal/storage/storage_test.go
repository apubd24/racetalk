package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/security"
)

// fakeS3 starts an in-process S3 server with one bucket and returns a connection to it.
func fakeS3(t *testing.T) (*Service, *Connection) {
	t.Helper()
	be := s3mem.New()
	if err := be.CreateBucket("rt-media"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(gofakes3.New(be).Server())
	t.Cleanup(srv.Close)
	sealer, _ := security.NewSealer([]byte("0123456789abcdef0123456789abcdef"))
	s := New(&app.Deps{Sealer: sealer})
	c := &Connection{Name: "test", Provider: "minio", Endpoint: strings.TrimPrefix(srv.URL, "http://"), UseSSL: false, PathStyle: true,
		Region: "us-east-1", Bucket: "rt-media", Prefix: "racetalk", AccessKey: "ak", secret: sealer.Seal("sk")}
	return s, c
}

func TestConnectionTestRoundTrip(t *testing.T) {
	s, c := fakeS3(t)
	if err := s.Test(context.Background(), c); err != nil {
		t.Fatalf("storage test failed: %v", err)
	}
	c2 := *c
	c2.Bucket = "missing"
	if err := s.Test(context.Background(), &c2); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing bucket must fail clearly, got %v", err)
	}
}

func TestPresignedPutWorks(t *testing.T) {
	s, c := fakeS3(t)
	cl, err := s.client(c)
	if err != nil {
		t.Fatal(err)
	}
	k := objectKey(c, nil, "recordings", "id1", "../../etc/pass wd.wav")
	if !strings.HasPrefix(k, "racetalk/recordings/platform/") || strings.Contains(k, "..") || strings.Contains(k, " ") {
		t.Fatalf("unsafe key %q", k)
	}
	u, err := cl.PresignedPutObject(context.Background(), c.Bucket, k, 600e9)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("PUT", u.String(), strings.NewReader("RIFF....WAVE"))
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("presigned upload failed: %v %v", err, res)
	}
}
