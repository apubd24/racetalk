// Package mediasync runs on every Asterisk node ("racetalk media-sync"). It moves call recordings
// and voicemail from the node's local disk into the bucket the Global Admin assigned, using
// presigned upload URLs from the API, so media nodes never hold storage credentials and a node can
// be replaced without losing files.
//
// Recordings: <RT_REC_DIR>/<tenant id>/<call id>.wav (written by MixMonitor). Uploaded, linked to
// the CDR, then deleted locally.
// Voicemail: <RT_VM_DIR>/<tenant slug>/<mailbox>/INBOX/msgNNNN.wav (+ .txt). Uploaded once and
// marked with a ".uploaded" file; the local copy stays for message-waiting lamps unless
// DeleteVoicemail is set.
package mediasync

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Syncer struct {
	API             string // RT_API_URL (internal API)
	Token           string // RT_INTERNAL_TOKEN
	RecDir          string
	VMDir           string
	DeleteVoicemail bool
	MinAge          time.Duration // a file must be unchanged this long (still being written otherwise)
	HTTP            *http.Client
}

func (s *Syncer) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

type apiError struct {
	Status int
	Code   string
}

func (e *apiError) Error() string { return fmt.Sprintf("api %d %s", e.Status, e.Code) }

func (s *Syncer) call(ctx context.Context, path string, in, out any) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(s.API, "/")+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", s.Token)
	res, err := s.client().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		json.Unmarshal(data, &e)
		return &apiError{res.StatusCode, e.Error.Code}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (s *Syncer) upload(ctx context.Context, file string, meta map[string]any) (string, error) {
	var rv struct {
		ObjectID    string `json:"object_id"`
		URL         string `json:"url"`
		ContentType string `json:"content_type"`
	}
	if err := s.call(ctx, "/internal/v1/storage/uploads", meta, &rv); err != nil {
		return "", err
	}
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, _ := f.Stat()
	req, err := http.NewRequestWithContext(ctx, "PUT", rv.URL, f)
	if err != nil {
		return "", err
	}
	req.ContentLength = st.Size()
	req.Header.Set("Content-Type", rv.ContentType)
	res, err := s.client().Do(req)
	if err != nil {
		return "", err
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return "", fmt.Errorf("bucket upload: http %d", res.StatusCode)
	}
	return rv.ObjectID, nil
}

func (s *Syncer) stable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && time.Since(st.ModTime()) >= s.MinAge && st.Size() > 0
}

// Once scans both directories one time and returns how many files were stored.
func (s *Syncer) Once(ctx context.Context) int {
	return s.recordings(ctx) + s.voicemail(ctx)
}

func (s *Syncer) recordings(ctx context.Context) int {
	if s.RecDir == "" {
		return 0
	}
	files, _ := filepath.Glob(filepath.Join(s.RecDir, "*", "*.wav"))
	done := 0
	for _, f := range files {
		if !s.stable(f) {
			continue
		}
		tenant := filepath.Base(filepath.Dir(f))
		callID := strings.TrimSuffix(filepath.Base(f), ".wav")
		meta := map[string]any{"kind": "recording", "tenant_id": tenant, "call_id": callID, "filename": filepath.Base(f)}
		side := f + ".obj"
		obj := ""
		if b, err := os.ReadFile(side); err == nil {
			obj = strings.TrimSpace(string(b)) // uploaded before, only the CDR link was pending
		}
		if obj == "" {
			id, err := s.upload(ctx, f, meta)
			if err != nil {
				slog.Warn("recording upload", "file", f, "err", err)
				continue
			}
			obj = id
			os.WriteFile(side, []byte(obj), 0o640)
		}
		err := s.call(ctx, "/internal/v1/storage/uploads/"+obj+"/done", meta, nil)
		if ae, ok := err.(*apiError); ok && ae.Code == "cdr_pending" {
			continue // the CDR arrives at hangup; try again next round
		}
		if err != nil {
			slog.Warn("recording confirm", "file", f, "err", err)
			continue
		}
		os.Remove(f)
		os.Remove(side)
		done++
	}
	return done
}

func readVMInfo(txt string) (caller string, dur int) {
	f, err := os.Open(txt)
	if err != nil {
		return "", 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		switch k {
		case "callerid":
			caller = v
		case "duration":
			dur, _ = strconv.Atoi(v)
		}
	}
	return
}

func (s *Syncer) voicemail(ctx context.Context) int {
	if s.VMDir == "" {
		return 0
	}
	files, _ := filepath.Glob(filepath.Join(s.VMDir, "*", "*", "INBOX", "msg*.wav"))
	done := 0
	for _, f := range files {
		mark := f + ".uploaded"
		if _, err := os.Stat(mark); err == nil || !s.stable(f) {
			continue
		}
		box := filepath.Dir(filepath.Dir(f))
		slug := filepath.Base(filepath.Dir(box))
		caller, dur := readVMInfo(strings.TrimSuffix(f, ".wav") + ".txt")
		meta := map[string]any{"kind": "voicemail", "tenant_slug": slug, "mailbox": filepath.Base(box), "caller": caller,
			"duration_s": dur, "filename": filepath.Base(f)}
		id, err := s.upload(ctx, f, meta)
		if err != nil {
			slog.Warn("voicemail upload", "file", f, "err", err)
			continue
		}
		if err := s.call(ctx, "/internal/v1/storage/uploads/"+id+"/done", meta, nil); err != nil {
			slog.Warn("voicemail confirm", "file", f, "err", err)
			continue
		}
		if s.DeleteVoicemail {
			os.Remove(f)
			os.Remove(strings.TrimSuffix(f, ".wav") + ".txt")
		} else {
			os.WriteFile(mark, []byte(id), 0o640)
		}
		done++
	}
	return done
}

// Run scans every 15 seconds until ctx ends.
func (s *Syncer) Run(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		if n := s.Once(ctx); n > 0 {
			slog.Info("media stored", "files", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
