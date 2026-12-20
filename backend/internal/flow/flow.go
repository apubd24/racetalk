// Package flow is the single flow runtime model used by IVRs, campaign scripts and AI hand-offs.
// It is pure (no I/O): the media controller (ARI) asks Step what to do next and reports results back.
package flow

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Definition is stored in flows.definition and edited in the portal's flow builder.
type Definition struct {
	Start string           `json:"start"`
	Nodes map[string]*Node `json:"nodes"`
}

// Node types: menu, play, time_check, transfer, collect, hangup.
type Node struct {
	Type      string            `json:"type"`
	Prompt    map[string]string `json:"prompt,omitempty"`  // lang -> TTS text; "audio" -> stored file key
	Options   map[string]string `json:"options,omitempty"` // digit -> target
	Timeout   int               `json:"timeout_seconds,omitempty"`
	MaxTries  int               `json:"max_tries,omitempty"`
	NoInput   string            `json:"no_input,omitempty"`  // target
	Invalid   string            `json:"invalid,omitempty"`   // target
	Next      string            `json:"next,omitempty"`      // target
	Target    string            `json:"target,omitempty"`    // transfer target
	TimeRule  *TimeSpec         `json:"time_rule,omitempty"` // time_check
	Open      string            `json:"open,omitempty"`
	Closed    string            `json:"closed,omitempty"`
	Variable  string            `json:"variable,omitempty"` // collect
	MaxDigits int               `json:"max_digits,omitempty"`
}

// Target syntax: node:<id> | queue:<name> | extension:<num> | voicemail:<num> | ai:<name> | flow:<name> | external:<number> | hangup
type Target struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

func ParseTarget(s string) (Target, error) {
	if s == "hangup" || s == "" {
		return Target{Kind: "hangup"}, nil
	}
	k, r, ok := strings.Cut(s, ":")
	if !ok || r == "" {
		return Target{}, fmt.Errorf("bad target %q", s)
	}
	switch k {
	case "node", "queue", "extension", "voicemail", "ai", "flow", "external", "ring_group":
		return Target{Kind: k, Ref: r}, nil
	}
	return Target{}, fmt.Errorf("unknown target kind %q", k)
}

// Validate checks node types and that every target parses and every node: reference exists.
func (d *Definition) Validate() error {
	if d.Nodes[d.Start] == nil {
		return fmt.Errorf("start node %q missing", d.Start)
	}
	check := func(id, s string) error {
		if s == "" {
			return nil
		}
		t, err := ParseTarget(s)
		if err != nil {
			return fmt.Errorf("node %s: %w", id, err)
		}
		if t.Kind == "node" && d.Nodes[t.Ref] == nil {
			return fmt.Errorf("node %s: unknown node %s", id, t.Ref)
		}
		return nil
	}
	for id, n := range d.Nodes {
		switch n.Type {
		case "menu", "play", "time_check", "transfer", "collect", "hangup":
		default:
			return fmt.Errorf("node %s: unknown type %q", id, n.Type)
		}
		for _, s := range []string{n.NoInput, n.Invalid, n.Next, n.Target, n.Open, n.Closed} {
			if err := check(id, s); err != nil {
				return err
			}
		}
		for _, s := range n.Options {
			if err := check(id, s); err != nil {
				return err
			}
		}
	}
	return nil
}

func Parse(raw []byte) (*Definition, error) {
	var d Definition
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	return &d, d.Validate()
}

// Action tells the controller what to do.
type Action struct {
	Kind      string  `json:"kind"` // prompt_collect | play | route | hangup
	Node      string  `json:"node,omitempty"`
	Prompt    string  `json:"prompt,omitempty"`
	Audio     string  `json:"audio,omitempty"`
	MaxDigits int     `json:"max_digits,omitempty"`
	Timeout   int     `json:"timeout_seconds,omitempty"`
	Route     *Target `json:"route,omitempty"`
}

// State is carried by the controller between steps.
type State struct {
	Node  string            `json:"node"`
	Tries int               `json:"tries"`
	Lang  string            `json:"lang"`
	Vars  map[string]string `json:"vars,omitempty"`
	Steps int               `json:"steps"`
}

const maxSteps = 50 // loop guard

// Enter starts the flow.
func (d *Definition) Enter(lang string, now time.Time) (Action, State) {
	st := State{Node: d.Start, Lang: lang, Vars: map[string]string{}}
	return d.run(&st, now), st
}

// Input reports DTMF (empty string = timeout) for the node waiting in prompt_collect, or "" after play finished.
func (d *Definition) Input(st *State, digits string, now time.Time) Action {
	n := d.Nodes[st.Node]
	if n == nil {
		return Action{Kind: "hangup"}
	}
	switch n.Type {
	case "menu":
		if digits == "" {
			st.Tries++
			if st.Tries >= max(n.MaxTries, 1) {
				return d.goTo(st, n.NoInput, now)
			}
			return d.run(st, now)
		}
		if t, ok := n.Options[digits]; ok {
			return d.goTo(st, t, now)
		}
		st.Tries++
		if st.Tries >= max(n.MaxTries, 1) {
			if n.Invalid != "" {
				return d.goTo(st, n.Invalid, now)
			}
			return d.goTo(st, n.NoInput, now)
		}
		return d.run(st, now)
	case "collect":
		if st.Vars == nil {
			st.Vars = map[string]string{}
		}
		st.Vars[n.Variable] = digits
		return d.goTo(st, n.Next, now)
	case "play":
		return d.goTo(st, n.Next, now)
	}
	return Action{Kind: "hangup"}
}

func (d *Definition) goTo(st *State, target string, now time.Time) Action {
	t, err := ParseTarget(target)
	if err != nil || t.Kind == "hangup" {
		return Action{Kind: "hangup"}
	}
	if t.Kind == "node" {
		st.Node, st.Tries = t.Ref, 0
		return d.run(st, now)
	}
	return Action{Kind: "route", Route: &t}
}

func (d *Definition) prompt(n *Node, lang string) (string, string) {
	if a := n.Prompt["audio"]; a != "" {
		return "", a
	}
	if p := n.Prompt[lang]; p != "" {
		return p, ""
	}
	for _, l := range []string{"bn", "en"} {
		if p := n.Prompt[l]; p != "" {
			return p, ""
		}
	}
	return "", ""
}

func (d *Definition) run(st *State, now time.Time) Action {
	st.Steps++
	if st.Steps > maxSteps {
		return Action{Kind: "hangup"}
	}
	n := d.Nodes[st.Node]
	if n == nil {
		return Action{Kind: "hangup"}
	}
	switch n.Type {
	case "menu":
		p, a := d.prompt(n, st.Lang)
		return Action{Kind: "prompt_collect", Node: st.Node, Prompt: p, Audio: a, MaxDigits: 1, Timeout: max(n.Timeout, 5)}
	case "collect":
		p, a := d.prompt(n, st.Lang)
		return Action{Kind: "prompt_collect", Node: st.Node, Prompt: p, Audio: a, MaxDigits: max(n.MaxDigits, 1), Timeout: max(n.Timeout, 8)}
	case "play":
		p, a := d.prompt(n, st.Lang)
		return Action{Kind: "play", Node: st.Node, Prompt: p, Audio: a}
	case "time_check":
		if n.TimeRule == nil || n.TimeRule.IsOpen(now) {
			return d.goTo(st, n.Open, now)
		}
		return d.goTo(st, n.Closed, now)
	case "transfer":
		return d.goTo(st, n.Target, now)
	}
	return Action{Kind: "hangup"}
}

// TimeSpec is an office-hours rule.
type TimeSpec struct {
	Days     []string `json:"days"`
	Open     string   `json:"open"`
	Close    string   `json:"close"`
	Timezone string   `json:"timezone,omitempty"`
	Holidays string   `json:"holidays,omitempty"` // "bd" = Bangladesh fixed-date public holidays
}

// Fixed-date BD public holidays (month-day). Lunar holidays (Eid etc.) are loaded per year by Super Admin.
var bdFixedHolidays = map[string]bool{
	"02-21": true, "03-17": true, "03-26": true, "04-14": true, "05-01": true, "08-05": true, "12-16": true, "12-25": true,
}

func (t *TimeSpec) IsOpen(now time.Time) bool {
	tz := t.Timezone
	if tz == "" {
		tz = "Asia/Dhaka"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.FixedZone("BDT", 6*3600)
	}
	l := now.In(loc)
	if t.Holidays == "bd" && bdFixedHolidays[l.Format("01-02")] {
		return false
	}
	day := strings.ToLower(l.Weekday().String()[:3])
	okDay := len(t.Days) == 0
	for _, d := range t.Days {
		if strings.ToLower(d) == day {
			okDay = true
		}
	}
	if !okDay {
		return false
	}
	hm := l.Format("15:04")
	return hm >= t.Open && hm < t.Close
}
