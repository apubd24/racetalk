// Package mediagw is the AI Media Gateway: the only component that touches call audio for AI
// agents. Asterisk streams each AI call to it over AudioSocket (TCP, signed linear 16-bit 8 kHz
// mono, 20 ms frames). The gateway runs voice activity detection, cuts the caller's speech into
// utterances, sends each one to the AI Voice Agent Runtime (STT -> LLM + RAG -> TTS), plays the
// reply back, and stops playback the moment the caller talks over it (barge-in).
//
// The gateway keeps no business logic and no provider keys; it can be scaled out and placed next
// to the Asterisk nodes, while the runtime scales separately next to the AI providers.
package mediagw

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// AudioSocket frame types (Asterisk res_audiosocket).
const (
	KindHangup = 0x00
	KindUUID   = 0x01
	KindDTMF   = 0x03
	KindAudio  = 0x10
	KindError  = 0xff
)

const (
	SampleRate   = 8000
	FrameMs      = 20
	FrameSamples = SampleRate * FrameMs / 1000 // 160
	FrameBytes   = FrameSamples * 2            // 320
)

type Frame struct {
	Kind    byte
	Payload []byte
}

// ReadFrame reads one AudioSocket frame: 1 byte kind, 2 bytes big-endian length, payload.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [3]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	n := binary.BigEndian.Uint16(hdr[1:])
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return Frame{}, err
	}
	return Frame{Kind: hdr[0], Payload: p}, nil
}

// WriteFrame writes one AudioSocket frame.
func WriteFrame(w io.Writer, kind byte, payload []byte) error {
	if len(payload) > 65535 {
		return errors.New("audiosocket payload too large")
	}
	buf := make([]byte, 3+len(payload))
	buf[0] = kind
	binary.BigEndian.PutUint16(buf[1:], uint16(len(payload)))
	copy(buf[3:], payload)
	_, err := w.Write(buf)
	return err
}

// UUIDString formats the 16-byte UUID payload.
func UUIDString(b []byte) (string, error) {
	if len(b) != 16 {
		return "", fmt.Errorf("uuid frame has %d bytes", len(b))
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// ParseUUID turns a canonical UUID string into the 16-byte AudioSocket payload.
func ParseUUID(s string) ([]byte, error) {
	var out []byte
	hex := ""
	for _, c := range s {
		if c != '-' {
			hex += string(c)
		}
	}
	if len(hex) != 32 {
		return nil, errors.New("bad uuid")
	}
	for i := 0; i < 32; i += 2 {
		var b byte
		if _, err := fmt.Sscanf(hex[i:i+2], "%02x", &b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}
