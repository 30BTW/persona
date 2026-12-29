package assistantwire

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAssistantMessageOriginForwardAndBackwardCompat(t *testing.T) {
	for _, o := range AssistantMessageOrigins {
		if !o.Known() {
			t.Errorf("origin %q should be Known", o)
		}
	}
	if AssistantMessageOrigin("future_origin").Known() {
		t.Error("unknown origin must not be Known")
	}
	for _, k := range AssistantMessageSenderKinds {
		if !k.Known() {
			t.Errorf("sender_kind %q should be Known", k)
		}
	}
	if AssistantMessageSenderKind("future_sender").Known() {
		t.Error("unknown sender_kind must not be Known")
	}

	legacy := AssistantMessage{Seq: 1, At: time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC), Role: "user", Text: "plain"}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["origin"]; ok {
		t.Fatalf("empty origin present in %s", raw)
	}
	if _, ok := fields["sender_kind"]; ok {
		t.Fatalf("empty sender_kind present in %s", raw)
	}

	var future AssistantMessage
	if err := json.Unmarshal([]byte(`{"seq":2,"at":"2026-05-01T10:01:00Z","role":"user","text":"x","origin":"future_origin","sender_kind":"future_sender"}`), &future); err != nil {
		t.Fatal(err)
	}
	if future.Origin != "future_origin" || future.SenderKind != "future_sender" {
		t.Fatalf("decoded future = %+v", future)
	}
}
