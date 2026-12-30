package externalsources

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWatchInCooldownAndTarget(t *testing.T) {
	base := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	watch := w.ExternalWatch{
		ID:              "watch_cooldown",
		MachineID:       "srv",
		SessionID:       "origin",
		CooldownSeconds: 180,
		LastTriggeredAt: base,
	}
	if !WatchInCooldown(watch, base.Add(60*time.Second)) {
		t.Fatal("expected watch to be in cooldown 60s after trigger")
	}
	if WatchInCooldown(watch, base.Add(180*time.Second)) {
		t.Fatal("expected watch cooldown to expire at 180s")
	}
	if WatchInCooldown(w.ExternalWatch{CooldownSeconds: 180}, base) {
		t.Fatal("watch with zero LastTriggeredAt must not be in cooldown")
	}
	if WatchInCooldown(w.ExternalWatch{LastTriggeredAt: base}, base) {
		t.Fatal("watch with zero CooldownSeconds must not be in cooldown")
	}

	m, s, explicit := WatchWakeTarget(watch, "fallback")
	if m != "srv" || s != "origin" || explicit {
		t.Fatalf("origin target = (%q, %q, %v), want (srv, origin, false)", m, s, explicit)
	}
	watch.TargetSessionID = "claude.target"
	m, s, explicit = WatchWakeTarget(watch, "fallback")
	if m != "fallback" || s != "claude.target" || !explicit {
		t.Fatalf("explicit default machine target = (%q, %q, %v), want (fallback, claude.target, true)", m, s, explicit)
	}
	watch.TargetMachineID = "box-1"
	m, s, explicit = WatchWakeTarget(watch, "fallback")
	if m != "box-1" || s != "claude.target" || !explicit {
		t.Fatalf("explicit machine target = (%q, %q, %v), want (box-1, claude.target, true)", m, s, explicit)
	}
}

func TestWatchWakeSendParams(t *testing.T) {
	method, params := WatchWakeSendParams("claude.target", "wake body", "key-1", true)
	if method != w.DeviceSessionSendOnce {
		t.Fatalf("coding method = %q, want %q", method, w.DeviceSessionSendOnce)
	}
	if _, hasResume := params["resume_only"]; hasResume {
		t.Fatal("coding send must not set resume_only")
	}

	method, params = WatchWakeSendParams("assistant-target", "wake body", "key-2", false)
	if method != w.DeviceAssistantSend {
		t.Fatalf("assistant method = %q, want %q", method, w.DeviceAssistantSend)
	}
	if params["resume_only"] != true {
		t.Fatalf("assistant resume_only = %v, want true", params["resume_only"])
	}
}

func TestClassifyWatchWakeError(t *testing.T) {
	const id = w.ExternalWatchID("watch_target")
	// Explicit coding target failure never falls back to a new chat.
	handled, queue, clear, _, err := ClassifyWatchWakeError(id, "claude.target", true, true, false, errors.Join(rpc.ErrNotSent, errors.New("target gone")))
	if !handled || queue || clear || err == nil {
		t.Fatalf("coding failure: handled=%v queue=%v clear=%v err=%v", handled, queue, clear, err)
	}
	// Uncertain coding send keeps the hit claimed (err == nil).
	handled, queue, clear, _, err = ClassifyWatchWakeError(id, "claude.target", true, true, true, errors.New("timeout"))
	if !handled || queue || clear || err != nil {
		t.Fatalf("coding unknown: handled=%v queue=%v clear=%v err=%v", handled, queue, clear, err)
	}
	// Explicit assistant target failure stays handled=true and clears wake.
	handled, queue, clear, _, err = ClassifyWatchWakeError(id, "assistant-target", true, false, false, apierr.ErrOffline)
	if !handled || queue || !clear || !errors.Is(err, apierr.ErrOffline) {
		t.Fatalf("explicit offline: handled=%v queue=%v clear=%v err=%v", handled, queue, clear, err)
	}
	// Explicit assistant target safety refusal queues relay.
	handled, queue, clear, _, err = ClassifyWatchWakeError(id, "assistant-target", true, false, false, safetyrefusal.ErrWaits)
	if !handled || !queue || !clear || err != nil {
		t.Fatalf("safety refusal: handled=%v queue=%v clear=%v err=%v", handled, queue, clear, err)
	}
	// Non-explicit origin offline allows fallback (handled=false).
	handled, queue, clear, _, err = ClassifyWatchWakeError(id, "origin", false, false, false, apierr.ErrOffline)
	if handled || queue || !clear || err != nil {
		t.Fatalf("origin fallback: handled=%v queue=%v clear=%v err=%v", handled, queue, clear, err)
	}
}
