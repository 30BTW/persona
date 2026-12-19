package agentwait

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestValidateEffortValue(t *testing.T) {
	for _, valid := range []string{"", "  ", "auto", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", " high "} {
		got, err := ValidateEffortValue(valid)
		if err != nil {
			t.Fatalf("ValidateEffortValue(%q) err = %v", valid, err)
		}
		if got != strings.TrimSpace(valid) {
			t.Fatalf("ValidateEffortValue(%q) = %q, want %q", valid, got, strings.TrimSpace(valid))
		}
	}
	for _, bad := range []string{"turbo", "HIGH", "extreme", "low\n/exit"} {
		if _, err := ValidateEffortValue(bad); err == nil {
			t.Fatalf("ValidateEffortValue(%q) = nil, want error", bad)
		}
	}
}

func TestValidateSendEffortGuards(t *testing.T) {
	running := proto.Session{
		SessionID: "s1",
		Status:    proto.StatusIdle,
		Efforts:   []string{"low", "high", "max"},
		Capabilities: &proto.SessionCapabilities{
			Read:  true,
			Send:  true,
			Modes: proto.CanModes(true),
			Model: proto.Bool(true),
		},
	}

	if err := ValidateSendEffort(running, "Codex", "Studio", "", false, false, false); err != nil {
		t.Fatalf("empty effort should pass: %v", err)
	}
	if err := ValidateSendEffort(running, "Codex", "Studio", "low", false, false, false); err != nil {
		t.Fatalf("supported effort on running agent should pass: %v", err)
	}
	if err := ValidateSendEffort(running, "Codex", "Studio", "auto", false, false, false); err != nil {
		t.Fatalf("auto effort on running agent should pass: %v", err)
	}

	refusals := []struct {
		name      string
		sess      proto.Session
		effort    string
		resume    bool
		isStopped bool
		isExit    bool
		want      string
	}{
		{"exit command", running, "low", false, false, true, "/exit or /quit"},
		{"stopped session", running, "low", false, true, false, "only adjusts a running Agent"},
		{"offline status", proto.Session{SessionID: "s1", Status: proto.StatusOffline}, "low", false, false, false, "only adjusts a running Agent"},
		{"resume flag", running, "low", true, false, false, "cannot be combined with resume"},
		{"unsupported effort", running, "xhigh", false, false, false, "supported: low, high, max"},
		{
			"modes=false without efforts or model",
			proto.Session{
				SessionID:      "s1",
				Status:         proto.StatusIdle,
				ReadOnlyReason: "desktop app",
				Capabilities:   &proto.SessionCapabilities{Send: true, Modes: proto.CanModes(false), Model: proto.Bool(false)},
			},
			"high", false, false, false, "desktop app",
		},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSendEffort(tc.sess, "Codex", "Studio", tc.effort, tc.resume, tc.isStopped, tc.isExit)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestNeedsApplyAndCompensateSendEffort(t *testing.T) {
	sess := proto.Session{SessionID: "s1", Status: proto.StatusIdle, Effort: "high"}
	if NeedsEffortApply(sess, "") {
		t.Fatalf("empty effort should not apply")
	}
	if NeedsEffortApply(sess, "high") {
		t.Fatalf("matching effort should be a no-op")
	}
	if !NeedsEffortApply(sess, "low") {
		t.Fatalf("different effort should apply")
	}
	if !NeedsEffortApply(sess, "auto") {
		t.Fatalf("auto effort should always forward to node")
	}

	// 1. No-op when effort already matches -> zero RPCs.
	called := 0
	note, mutated, err := ApplySendEffort(context.Background(), func(_ context.Context, _ map[string]any, _ any) error {
		called++
		return nil
	}, sess, "Codex", "Studio", "high")
	if err != nil || note != "" || mutated || called != 0 {
		t.Fatalf("no-op apply = (%q, %v, %v, calls=%d), want empty/false and 0 calls", note, mutated, err, called)
	}

	// 2. Applied immediately -> sends session_id & effort, returns receipt note and mutated=true.
	var gotParams map[string]any
	note, mutated, err = ApplySendEffort(context.Background(), func(_ context.Context, params map[string]any, _ any) error {
		gotParams = params
		return nil
	}, sess, "Codex", "Studio", "low")
	if err != nil || !mutated || note != " Effort set to low." {
		t.Fatalf("applied = (%q, %v, %v), want ' Effort set to low.', true, nil", note, mutated, err)
	}
	if gotParams["session_id"] != "s1" || gotParams["effort"] != "low" {
		t.Fatalf("unexpected RPC params: %+v", gotParams)
	}

	// 3. PendingEffort queued when agent is mid-turn.
	note, mutated, err = ApplySendEffort(context.Background(), func(_ context.Context, _ map[string]any, out any) error {
		r := out.(*struct {
			Changed       *bool  `json:"changed"`
			Applied       string `json:"applied"`
			PendingEffort string `json:"pending_effort"`
		})
		r.PendingEffort = "max"
		return nil
	}, sess, "Codex", "Studio", "max")
	if err != nil || !mutated || note != " Effort max queued for end of current turn." {
		t.Fatalf("queued = (%q, %v, %v)", note, mutated, err)
	}

	// 4. Stopped-session deferred save (applied="resume") must fail closed before sending.
	_, mutated, err = ApplySendEffort(context.Background(), func(_ context.Context, _ map[string]any, out any) error {
		r := out.(*struct {
			Changed       *bool  `json:"changed"`
			Applied       string `json:"applied"`
			PendingEffort string `json:"pending_effort"`
		})
		r.Applied = "resume"
		return nil
	}, sess, "Codex", "Studio", "low")
	if err == nil || mutated || !strings.Contains(err.Error(), "deferred effort") {
		t.Fatalf("deferred resume apply = (mutated=%v, err=%v), want fail-closed error", mutated, err)
	}

	// 5. Node error fails closed with "nothing was sent".
	_, mutated, err = ApplySendEffort(context.Background(), func(_ context.Context, _ map[string]any, _ any) error {
		return errors.New("unsupported runtime")
	}, sess, "Codex", "Studio", "low")
	if err == nil || mutated || !strings.Contains(err.Error(), "nothing was sent") {
		t.Fatalf("expected fail-closed error, got mutated=%v err=%v", mutated, err)
	}

	// 6. CompensateSendEffort restores prior effort when send failed cleanly and owner hasn't changed effort.
	var restored map[string]any
	baseErr := errors.New("dialog_open")
	gotErr := CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, _ any) error {
		restored = p
		return nil
	}, proto.Session{SessionID: "s1", Effort: "low"}, "high", "low", baseErr, false)
	if !errors.Is(gotErr, baseErr) || strings.Contains(gotErr.Error(), "already updated") {
		t.Fatalf("clean restore err = %v", gotErr)
	}
	if restored["effort"] != "high" {
		t.Fatalf("expected restore to 'high', got %+v", restored)
	}

	// 7. CompensateSendEffort preserves intervening owner change and annotates error.
	restored = nil
	gotErr = CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, _ any) error {
		restored = p
		return nil
	}, proto.Session{SessionID: "s1", Effort: "max"}, "high", "low", baseErr, false)
	if restored != nil || !strings.Contains(gotErr.Error(), "already updated to low") {
		t.Fatalf("owner-changed compensation = (restored=%+v, err=%v)", restored, gotErr)
	}
}

func TestDecodeAgentModesArgsValidation(t *testing.T) {
	bad := []struct {
		name string
		raw  string
		want string
	}{
		{"empty changes", `{"machine":"mac","session_id":"s1"}`, "at least one of model, effort, or permission_mode"},
		{"unknown launcher", `{"machine":"mac","session_id":"s1","launcher":"other","model":"opus"}`, "unknown field"},
		{"unknown ultracode", `{"machine":"mac","session_id":"s1","ultracode":true}`, "unknown field"},
		{"unknown service_tier", `{"machine":"mac","session_id":"s1","service_tier":"fast"}`, "unknown field"},
		{"trailing JSON", `{"machine":"mac","session_id":"s1","model":"opus"}{}`, "exactly one JSON object"},
		{"invalid permission_mode", `{"machine":"mac","session_id":"s1","permission_mode":"root"}`, "invalid permission_mode"},
		{"invalid effort", `{"machine":"mac","session_id":"s1","effort":"turbo"}`, "invalid effort"},
		{"control char in model", `{"machine":"mac","session_id":"s1","model":"opus\n/exit"}`, "control characters"},
		{"oversized model", `{"machine":"mac","session_id":"s1","model":"` + strings.Repeat("a", 201) + `"}`, "exceeds"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, _, _, err := DecodeAgentModesArgs([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}
