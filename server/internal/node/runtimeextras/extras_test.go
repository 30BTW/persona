package runtimeextras

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestObservedModes(t *testing.T) {
	params := json.RawMessage(`{"sessions":[
		{"session_id":"agy-one","observed_mode":"acceptEdits"},
		{"session_id":"agy-two","observed_mode":" default "},
		{"session_id":"agy-three","observed_mode":""},
		{"session_id":"agy-four"}
	]}`)
	got := ObservedModes(params)
	want := map[string]string{"agy-one": "acceptEdits", "agy-two": "default"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("observed modes = %#v, want %#v", got, want)
	}
	for _, raw := range []string{`{}`, `{"sessions":null}`, `{"sessions":{}}`, `[`, `{"sessions":[{"observed_mode":7}]}`} {
		if got := ObservedModes(json.RawMessage(raw)); got != nil {
			t.Errorf("%s: observed modes = %#v, want nil", raw, got)
		}
	}
}

func TestModeBaselineOnlyReportsChanges(t *testing.T) {
	var b ModeBaseline
	if from, changed := b.Changed("s1", "acceptEdits"); !changed || from != "" {
		t.Fatalf("first report = %q, %v; want empty previous and changed", from, changed)
	}
	if from, changed := b.Changed("s1", "acceptEdits"); changed || from != "acceptEdits" {
		t.Fatalf("same report = %q, %v; want unchanged", from, changed)
	}
	if from, changed := b.Changed("s1", "default"); !changed || from != "acceptEdits" {
		t.Fatalf("new mode = %q, %v; want previous acceptEdits and changed", from, changed)
	}
	if from, changed := b.Changed("s2", "plan"); !changed || from != "" {
		t.Fatalf("another session = %q, %v; want independent first report", from, changed)
	}
}

func TestResumeArgvs(t *testing.T) {
	validID := func(id string) bool { return id == "good" }
	params := json.RawMessage(`{"sessions":[
		{"session_id":"good","resume_argv":["pi","--session","one"]},
		{"session_id":"bad-id","resume_argv":["pi"]},
		{"session_id":"good","resume_argv":[]},
		{"session_id":"good","resume_argv":["pi","bad\nword"]}
	]}`)
	got := ResumeArgvs(params, validID)
	want := map[string][]string{"good": {"pi", "--session", "one"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resume argvs = %#v, want %#v", got, want)
	}
	if !Resumable("good", []string{"pi"}, validID) || Resumable("other", []string{"pi"}, validID) {
		t.Fatal("Resumable did not apply the node's session-id rule")
	}
}
