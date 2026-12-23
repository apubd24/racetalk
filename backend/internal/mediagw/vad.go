package mediagw

import (
	"encoding/binary"
	"math"
)

// VADConfig tunes the energy-based voice activity detector. Times are in milliseconds.
type VADConfig struct {
	MinSpeechMs   int     `json:"min_speech_ms"`  // speech must last this long to count (filters clicks)
	EndSilenceMs  int     `json:"end_silence_ms"` // silence that ends an utterance
	PreRollMs     int     `json:"pre_roll_ms"`    // audio kept from before speech started
	MaxUtterMs    int     `json:"max_utterance_ms"`
	BargeInMs     int     `json:"barge_in_ms"`       // speech this long during playback interrupts it
	MarginDB      float64 `json:"margin_db"`         // speech = this far above the noise floor
	FloorDB       float64 `json:"floor_db"`          // never treat audio quieter than this as speech
	PlaybackBoost float64 `json:"playback_boost_db"` // extra margin while the agent talks (line echo)
}

func DefaultVAD() VADConfig {
	return VADConfig{MinSpeechMs: 120, EndSilenceMs: 700, PreRollMs: 200, MaxUtterMs: 15000, BargeInMs: 240,
		MarginDB: 10, FloorDB: -45, PlaybackBoost: 6}
}

// LevelDB returns the RMS level of a slin16 frame in dBFS (-96 for silence).
func LevelDB(frame []byte) float64 {
	n := len(frame) / 2
	if n == 0 {
		return -96
	}
	var sum float64
	for i := 0; i < n; i++ {
		s := float64(int16(binary.LittleEndian.Uint16(frame[i*2:])))
		sum += s * s
	}
	rms := math.Sqrt(sum / float64(n))
	if rms < 1 {
		return -96
	}
	return 20 * math.Log10(rms/32768)
}

// Event is what the detector reports after each frame.
type Event int

const (
	EvNone        Event = iota
	EvSpeechStart       // caller started talking (used for barge-in)
	EvUtterance         // an utterance ended; Utterance() returns its audio
)

// VAD segments a stream of 20 ms frames into utterances.
type VAD struct {
	cfg       VADConfig
	floor     float64
	inSpeech  bool
	speechRun int // consecutive speech frames before confirming
	silence   int // consecutive silent frames while in speech
	pre       [][]byte
	buf       []byte
	utter     []byte
	Playing   bool // set by the session while the agent's audio is playing
}

func NewVAD(cfg VADConfig) *VAD { return &VAD{cfg: cfg, floor: -60} }

func ms(n int) int { return (n + FrameMs - 1) / FrameMs }

// Feed processes one frame.
func (v *VAD) Feed(frame []byte) Event {
	lvl := LevelDB(frame)
	thr := math.Max(v.floor+v.cfg.MarginDB, v.cfg.FloorDB)
	if v.Playing {
		thr += v.cfg.PlaybackBoost
	}
	speech := lvl > thr
	if !speech && !v.inSpeech {
		// adapt the noise floor slowly on non-speech audio
		v.floor = 0.95*v.floor + 0.05*lvl
	}
	if !v.inSpeech {
		v.pre = append(v.pre, frame)
		if len(v.pre) > ms(v.cfg.PreRollMs)+ms(v.cfg.MinSpeechMs) {
			v.pre = v.pre[1:]
		}
		if speech {
			v.speechRun++
		} else {
			v.speechRun = 0
		}
		need := ms(v.cfg.MinSpeechMs)
		if v.Playing {
			need = ms(v.cfg.BargeInMs)
		}
		if v.speechRun >= need {
			v.inSpeech, v.silence = true, 0
			v.buf = v.buf[:0]
			for _, f := range v.pre {
				v.buf = append(v.buf, f...)
			}
			v.pre = nil
			return EvSpeechStart
		}
		return EvNone
	}
	v.buf = append(v.buf, frame...)
	if speech {
		v.silence = 0
	} else {
		v.silence++
	}
	if v.silence >= ms(v.cfg.EndSilenceMs) || len(v.buf) >= ms(v.cfg.MaxUtterMs)*FrameBytes {
		// drop most of the trailing silence
		trim := (v.silence - ms(200)) * FrameBytes
		if trim > 0 && trim < len(v.buf) {
			v.buf = v.buf[:len(v.buf)-trim]
		}
		v.utter = append([]byte(nil), v.buf...)
		v.inSpeech, v.speechRun, v.silence = false, 0, 0
		v.buf = v.buf[:0]
		return EvUtterance
	}
	return EvNone
}

// Utterance returns the audio of the last finished utterance.
func (v *VAD) Utterance() []byte { return v.utter }

// InSpeech reports whether the caller is talking now.
func (v *VAD) InSpeech() bool { return v.inSpeech }
