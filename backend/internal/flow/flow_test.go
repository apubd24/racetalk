package flow

import (
	"testing"
	"time"
)

func welcome() *Definition {
	return &Definition{Start: "hours", Nodes: map[string]*Node{
		"hours": {Type: "time_check", TimeRule: &TimeSpec{Days: []string{"sun", "mon", "tue", "wed", "thu"}, Open: "09:00", Close: "18:00", Holidays: "bd"},
			Open: "node:menu", Closed: "voicemail:101"},
		"menu": {Type: "menu", Prompt: map[string]string{"bn": "স্বাগতম", "en": "Welcome"}, MaxTries: 2,
			Options: map[string]string{"1": "queue:Sales", "2": "ai:Receptionist", "0": "extension:101"}, NoInput: "voicemail:101"},
	}}
}

var dhaka = time.FixedZone("BDT", 6*3600)

func TestValidate(t *testing.T) {
	if err := welcome().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := welcome()
	bad.Nodes["menu"].Options["9"] = "node:missing"
	if bad.Validate() == nil {
		t.Fatal("expected error for missing node")
	}
}

func TestOfficeHoursMenu(t *testing.T) {
	d := welcome()
	sunday10 := time.Date(2026, 12, 20, 10, 0, 0, 0, dhaka) // Sunday
	a, st := d.Enter("bn", sunday10)
	if a.Kind != "prompt_collect" || a.Prompt != "স্বাগতম" {
		t.Fatalf("got %+v", a)
	}
	a = d.Input(&st, "1", sunday10)
	if a.Kind != "route" || a.Route.Kind != "queue" || a.Route.Ref != "Sales" {
		t.Fatalf("got %+v", a)
	}
}

func TestNoInputRetriesThenVoicemail(t *testing.T) {
	d := welcome()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, dhaka)
	_, st := d.Enter("en", now)
	a := d.Input(&st, "", now)
	if a.Kind != "prompt_collect" {
		t.Fatalf("first timeout should replay, got %+v", a)
	}
	a = d.Input(&st, "", now)
	if a.Kind != "route" || a.Route.Kind != "voicemail" {
		t.Fatalf("second timeout should go to voicemail, got %+v", a)
	}
}

func TestAfterHoursAndHoliday(t *testing.T) {
	d := welcome()
	friday := time.Date(2026, 12, 18, 11, 0, 0, 0, dhaka)
	if a, _ := d.Enter("en", friday); a.Kind != "route" || a.Route.Kind != "voicemail" {
		t.Fatalf("friday should be closed, got %+v", a)
	}
	victory := time.Date(2027, 12, 16, 11, 0, 0, 0, dhaka) // Thursday, Victory Day
	if a, _ := d.Enter("en", victory); a.Kind != "route" {
		t.Fatalf("holiday should be closed, got %+v", a)
	}
}
