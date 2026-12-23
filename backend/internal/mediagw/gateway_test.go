package mediagw

import (
	"context"
	"encoding/binary"
	"math"
	"net"
	"sync"
	"testing"
	"time"
)

func tone(ms int, dbfs float64) []byte {
	n := SampleRate * ms / 1000
	amp := math.Pow(10, dbfs/20) * 32767 * math.Sqrt2
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		v := int16(amp * math.Sin(2*math.Pi*440*float64(i)/SampleRate))
		binary.LittleEndian.PutUint16(out[i*2:], uint16(v))
	}
	return out
}

func silence(ms int) []byte { return make([]byte, SampleRate*ms/1000*2) }

func frames(pcm []byte) [][]byte {
	var out [][]byte
	for i := 0; i+FrameBytes <= len(pcm); i += FrameBytes {
		out = append(out, pcm[i:i+FrameBytes])
	}
	return out
}

func TestVADSegments(t *testing.T) {
	v := NewVAD(DefaultVAD())
	var evs []Event
	for _, f := range frames(append(append(append(silence(500), tone(600, -20)...), silence(900)...), tone(40, -20)...)) {
		if e := v.Feed(f); e != EvNone {
			evs = append(evs, e)
		}
	}
	if len(evs) != 2 || evs[0] != EvSpeechStart || evs[1] != EvUtterance {
		t.Fatalf("events %v", evs)
	}
	u := v.Utterance()
	ms := len(u) / 2 * 1000 / SampleRate
	if ms < 600 || ms > 1200 {
		t.Fatalf("utterance length %d ms, want about 600 ms + pre-roll + 200 ms tail", ms)
	}
	// a 40 ms click must not start speech
	if v.InSpeech() {
		t.Fatal("short click treated as speech")
	}
}

func TestVADQuietLineIgnored(t *testing.T) {
	v := NewVAD(DefaultVAD())
	for _, f := range frames(tone(2000, -55)) {
		if v.Feed(f) != EvNone {
			t.Fatal("audio below the floor must not be speech")
		}
	}
}

type fakeRuntime struct {
	mu       sync.Mutex
	turns    int
	barged   []bool
	ended    string
	bargeIns int
	endCh    chan struct{}
}

func (f *fakeRuntime) Start(ctx context.Context, s, g string) (*StartResp, error) {
	return &StartResp{Text: "hello", Audio: tone(400, -20), MaxSeconds: 30}, nil
}

func (f *fakeRuntime) Turn(ctx context.Context, s string, pcm []byte, b bool) (*TurnResp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turns++
	f.barged = append(f.barged, b)
	if f.turns == 1 {
		// a long answer the caller will interrupt
		return &TurnResp{Text: "long answer", Audio: tone(3000, -20), Action: "none"}, nil
	}
	return &TurnResp{Text: "bye", Audio: tone(100, -20), Action: "end_call", End: true}, nil
}

func (f *fakeRuntime) End(ctx context.Context, s, reason string, sec, b int) error {
	f.mu.Lock()
	f.ended, f.bargeIns = reason, b
	f.mu.Unlock()
	close(f.endCh)
	return nil
}

// TestCallWithBargeIn plays Asterisk: greeting, a question, then talks over the answer.
func TestCallWithBargeIn(t *testing.T) {
	rt := &fakeRuntime{endCh: make(chan struct{})}
	g := &Gateway{Name: "gw-test", Runtime: rt, VAD: DefaultVAD(), FrameInterval: 2 * time.Millisecond}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go g.Serve(ctx, ln)

	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	id, _ := ParseUUID("0f8fad5b-d9cb-469f-a165-70867728950e")
	WriteFrame(c, KindUUID, id)

	var mu sync.Mutex
	got, hung := 0, false
	go func() {
		for {
			f, err := ReadFrame(c)
			if err != nil {
				return
			}
			mu.Lock()
			if f.Kind == KindAudio {
				got++
			}
			if f.Kind == KindHangup {
				hung = true
			}
			mu.Unlock()
		}
	}()
	send := func(pcm []byte) {
		for _, f := range frames(pcm) {
			WriteFrame(c, KindAudio, f)
			time.Sleep(2 * time.Millisecond) // the gateway paces playback at the same 2 ms
		}
	}
	send(silence(400))   // greeting plays (400 ms = 20 frames)
	send(tone(600, -20)) // question
	send(silence(900))   // end of utterance -> turn 1, long answer starts
	time.Sleep(60 * time.Millisecond)
	send(tone(500, -20)) // caller talks over the answer -> barge-in
	send(silence(900))   // -> turn 2 (barged), agent ends the call
	select {
	case <-rt.endCh:
	case <-time.After(5 * time.Second):
		t.Fatal("session did not end")
	}
	mu.Lock()
	defer mu.Unlock()
	if rt.turns != 2 || rt.barged[0] || !rt.barged[1] {
		t.Fatalf("turns=%d barged=%v", rt.turns, rt.barged)
	}
	if rt.bargeIns != 1 || rt.ended != "agent_end_call" {
		t.Fatalf("barge-ins=%d reason=%s", rt.bargeIns, rt.ended)
	}
	// greeting 20 frames + part of the 150-frame answer + 5-frame goodbye: the answer was cut short
	if got < 25 || got > 150 {
		t.Fatalf("played %d frames; barge-in should have cut the 3 s answer", got)
	}
	if !hung {
		t.Fatal("gateway must send the AudioSocket hangup frame after end_call")
	}
}
