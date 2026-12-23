package mediagw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------- runtime client

type StartResp struct {
	Text       string     `json:"text"`
	Audio      []byte     `json:"audio"` // slin16 8 kHz, base64 in JSON
	MaxSeconds int        `json:"max_seconds"`
	Language   string     `json:"language"`
	VAD        *VADConfig `json:"vad,omitempty"`
}

type TurnResp struct {
	Transcript string `json:"transcript"`
	Text       string `json:"text"`
	Audio      []byte `json:"audio"`
	Action     string `json:"action"` // none | transfer | take_message | end_call
	End        bool   `json:"end"`    // close the AI leg after the audio played
}

// Runtime is the AI Voice Agent Runtime as the gateway sees it.
type Runtime interface {
	Start(ctx context.Context, session, gateway string) (*StartResp, error)
	Turn(ctx context.Context, session string, pcm []byte, bargedIn bool) (*TurnResp, error)
	End(ctx context.Context, session, reason string, seconds, bargeIns int) error
}

// HTTPRuntime calls the runtime over HTTP, trying each URL in turn.
type HTTPRuntime struct {
	URLs  []string
	Token string
	HTTP  *http.Client
}

func (h *HTTPRuntime) post(ctx context.Context, path, ctype string, body []byte, out any) error {
	cl := h.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 25 * time.Second}
	}
	var last error = errors.New("no AI runtime URL configured")
	for _, base := range h.URLs {
		req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(base, "/")+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", ctype)
		req.Header.Set("X-Internal-Token", h.Token)
		res, err := cl.Do(req)
		if err != nil {
			last = err
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(res.Body, 32<<20))
		res.Body.Close()
		if res.StatusCode >= 500 {
			last = fmt.Errorf("runtime %s: http %d", base, res.StatusCode)
			continue
		}
		if res.StatusCode >= 300 {
			return fmt.Errorf("runtime: http %d: %s", res.StatusCode, strings.TrimSpace(string(data)))
		}
		if out != nil {
			return json.Unmarshal(data, out)
		}
		return nil
	}
	return last
}

func (h *HTTPRuntime) Start(ctx context.Context, session, gateway string) (*StartResp, error) {
	var out StartResp
	b, _ := json.Marshal(map[string]string{"gateway": gateway})
	return &out, h.post(ctx, "/v1/sessions/"+session+"/start", "application/json", b, &out)
}

func (h *HTTPRuntime) Turn(ctx context.Context, session string, pcm []byte, bargedIn bool) (*TurnResp, error) {
	var out TurnResp
	q := "?barged_in=0"
	if bargedIn {
		q = "?barged_in=1"
	}
	return &out, h.post(ctx, "/v1/sessions/"+session+"/turn"+q, "audio/L16;rate=8000", pcm, &out)
}

func (h *HTTPRuntime) End(ctx context.Context, session, reason string, seconds, bargeIns int) error {
	b, _ := json.Marshal(map[string]any{"reason": reason, "seconds": seconds, "barge_ins": bargeIns})
	return h.post(ctx, "/v1/sessions/"+session+"/end", "application/json", b, nil)
}

// ---------------------------------------------------------------- player

// player writes the agent's audio to Asterisk at real-time pace and can be cut off instantly.
type player struct {
	mu       sync.Mutex
	w        io.Writer
	q        [][]byte
	interval time.Duration
	closed   bool
}

func (p *player) write(kind byte, payload []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return net.ErrClosed
	}
	return WriteFrame(p.w, kind, payload)
}

func (p *player) Play(pcm []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := 0; i < len(pcm); i += FrameBytes {
		f := make([]byte, FrameBytes)
		copy(f, pcm[i:min(i+FrameBytes, len(pcm))])
		p.q = append(p.q, f)
	}
}

func (p *player) Busy() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.q) > 0
}

func (p *player) Clear() {
	p.mu.Lock()
	p.q = nil
	p.mu.Unlock()
}

func (p *player) run(ctx context.Context) {
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return
		}
		if len(p.q) > 0 {
			f := p.q[0]
			p.q = p.q[1:]
			if err := WriteFrame(p.w, KindAudio, f); err != nil {
				p.closed = true
			}
		}
		p.mu.Unlock()
	}
}

func (p *player) waitIdle(ctx context.Context) {
	for p.Busy() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(p.interval):
		}
	}
}

// hangup sends the AudioSocket terminate frame; Asterisk then continues the dialplan.
func (p *player) hangup() {
	p.write(KindHangup, nil)
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

// ---------------------------------------------------------------- gateway

type Metrics struct {
	Active    atomic.Int64
	Sessions  atomic.Int64
	Turns     atomic.Int64
	BargeIns  atomic.Int64
	Failures  atomic.Int64
	TurnMsSum atomic.Int64
}

type Gateway struct {
	Name          string
	Runtime       Runtime
	VAD           VADConfig
	FrameInterval time.Duration // 20 ms in production; tests use less
	MaxSessions   int
	M             Metrics
}

// Serve accepts AudioSocket connections until ctx ends.
func (g *Gateway) Serve(ctx context.Context, ln net.Listener) error {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if g.MaxSessions > 0 && g.M.Active.Load() >= int64(g.MaxSessions) {
			slog.Warn("ai gateway full, refusing call", "active", g.M.Active.Load())
			WriteFrame(c, KindHangup, nil)
			c.Close()
			continue
		}
		go g.Handle(ctx, c)
	}
}

type turnResult struct {
	resp *TurnResp
	err  error
	dur  time.Duration
}

// Handle runs one AI call leg.
func (g *Gateway) Handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	g.M.Active.Add(1)
	g.M.Sessions.Add(1)
	defer g.M.Active.Add(-1)
	started := time.Now()

	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	f, err := ReadFrame(conn)
	if err != nil || f.Kind != KindUUID {
		g.M.Failures.Add(1)
		return
	}
	sid, err := UUIDString(f.Payload)
	if err != nil {
		g.M.Failures.Add(1)
		return
	}
	conn.SetReadDeadline(time.Time{})
	log := slog.With("session", sid)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	interval := g.FrameInterval
	if interval == 0 {
		interval = FrameMs * time.Millisecond
	}
	pl := &player{w: conn, interval: interval}
	go pl.run(ctx)

	reason := "caller_hangup"
	bargeIns := 0
	defer func() {
		ectx, ecancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ecancel()
		if err := g.Runtime.End(ectx, sid, reason, int(time.Since(started).Seconds()), bargeIns); err != nil {
			log.Warn("runtime end", "err", err)
		}
	}()

	sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
	st, err := g.Runtime.Start(sctx, sid, g.Name)
	scancel()
	if err != nil {
		log.Error("runtime start failed; returning the call to the dialplan", "err", err)
		g.M.Failures.Add(1)
		reason = "runtime_error"
		pl.hangup()
		return
	}
	cfg := g.VAD
	if st.VAD != nil {
		cfg = *st.VAD
	}
	vad := NewVAD(cfg)
	pl.Play(st.Audio)
	maxDur := time.Duration(st.MaxSeconds) * time.Second
	if maxDur <= 0 {
		maxDur = 10 * time.Minute
	}
	deadline := time.NewTimer(maxDur)
	defer deadline.Stop()

	frames := make(chan Frame, 64)
	readErr := make(chan error, 1)
	go func() {
		for {
			f, err := ReadFrame(conn)
			if err != nil {
				readErr <- err
				return
			}
			frames <- f
		}
	}()

	results := make(chan turnResult, 1)
	pending := false
	var queued []byte
	barged := false
	ending := false
	endCh := make(chan struct{})

	startTurn := func(pcm []byte, b bool) {
		pending = true
		go func() {
			t0 := time.Now()
			tctx, tcancel := context.WithTimeout(ctx, 25*time.Second)
			defer tcancel()
			r, err := g.Runtime.Turn(tctx, sid, pcm, b)
			results <- turnResult{r, err, time.Since(t0)}
		}()
	}

	for {
		select {
		case <-ctx.Done():
			reason = "shutdown"
			pl.hangup()
			return
		case <-deadline.C:
			reason = "max_duration"
			pl.hangup()
			return
		case <-readErr:
			return
		case <-endCh:
			return
		case f := <-frames:
			switch f.Kind {
			case KindHangup:
				return
			case KindError:
				reason = "asterisk_error"
				return
			case KindAudio:
				if ending {
					continue
				}
				vad.Playing = pl.Busy()
				switch vad.Feed(f.Payload) {
				case EvSpeechStart:
					if vad.Playing {
						pl.Clear() // barge-in: the caller talks over the agent
						bargeIns++
						barged = true
						g.M.BargeIns.Add(1)
					}
				case EvUtterance:
					u := vad.Utterance()
					if pending {
						queued = append(queued, u...)
					} else {
						startTurn(u, barged)
						barged = false
					}
				}
			}
		case r := <-results:
			pending = false
			g.M.Turns.Add(1)
			g.M.TurnMsSum.Add(r.dur.Milliseconds())
			if r.err != nil {
				log.Warn("turn failed", "err", r.err)
				g.M.Failures.Add(1)
			} else {
				if !vad.InSpeech() {
					pl.Play(r.resp.Audio)
				}
				if r.resp.End {
					ending = true
					reason = "agent_" + r.resp.Action
					go func() {
						pl.waitIdle(ctx)
						pl.hangup()
						close(endCh)
					}()
					continue
				}
			}
			if len(queued) > 0 {
				startTurn(queued, barged)
				queued, barged = nil, false
			}
		}
	}
}

// MetricsText renders Prometheus text format.
func (g *Gateway) MetricsText() string {
	return fmt.Sprintf("racetalk_ai_gateway_active_sessions %d\nracetalk_ai_gateway_sessions_total %d\nracetalk_ai_gateway_turns_total %d\n"+
		"racetalk_ai_gateway_barge_ins_total %d\nracetalk_ai_gateway_failures_total %d\nracetalk_ai_gateway_turn_ms_sum %d\n",
		g.M.Active.Load(), g.M.Sessions.Load(), g.M.Turns.Load(), g.M.BargeIns.Load(), g.M.Failures.Load(), g.M.TurnMsSum.Load())
}
