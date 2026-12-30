package classic

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

func TestWindowsPromptRegistration(t *testing.T) {
	for _, tc := range []struct {
		name, beforeID, afterID, afterType, status, reason, beforeStatus string
		pending, lost, beforeBlocked, beforePending                      bool
	}{
		{name: "cold registration", afterID: "registered-session", afterType: "claude", status: "idle"},
		{name: "stable registered", beforeID: "original-session", afterID: "original-session", afterType: "claude", status: "working"},
		{name: "stable unregistered", afterType: "claude", status: "idle"},
		{name: "idle to done", beforeID: "original-session", afterID: "original-session", afterType: "claude", status: "done"},
		{name: "done to done", beforeID: "original-session", afterID: "original-session", beforeStatus: "done", afterType: "claude", status: "done"},
		{name: "done to working", beforeID: "original-session", afterID: "original-session", beforeStatus: "done", afterType: "claude", status: "working"},
		{name: "done to idle", beforeID: "original-session", afterID: "original-session", beforeStatus: "done", afterType: "claude", status: "idle"},
		{name: "cold done registration", afterID: "registered-session", beforeStatus: "done", afterType: "claude", status: "done"},
		{name: "cold idle to done registration", afterID: "registered-session", afterType: "claude", status: "done"},
		{name: "done session switch", beforeID: "original-session", afterID: "different-session", beforeStatus: "done", afterType: "claude", status: "done", reason: "session_changed"},
		{name: "pending before paste", beforePending: true, reason: "before_unavailable"},
		{name: "unknown before paste", beforeStatus: "unknown", reason: "before_unknown_status"},
		{name: "offline before paste", beforeStatus: "offline", reason: "before_unknown_status"},
		{name: "session switch", beforeID: "original-session", afterID: "different-session", afterType: "claude", status: "idle", reason: "session_changed"},
		{name: "session disappears", beforeID: "original-session", afterType: "claude", status: "idle", reason: "session_changed"},
		{name: "agent switch", afterID: "registered-session", afterType: "codex", status: "idle", reason: "agent_changed"},
		{name: "dialog after paste", afterID: "registered-session", afterType: "claude", status: "blocked", reason: "after_blocked"},
		{name: "unknown status", afterType: "claude", status: "unknown", reason: "after_unknown_status"},
		{name: "missing status", afterType: "claude", reason: "after_unknown_status"},
		{name: "missing agent", status: "idle", reason: "after_no_agent"},
		{name: "launch pending", afterType: "claude", status: "idle", pending: true, reason: "after_unavailable"},
		{name: "connection lost", lost: true, reason: "after_unverified"},
		{name: "dialog before paste", beforeBlocked: true, reason: "before_blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			before := claudeAgent(tc.beforeID, "idle", "w1:p1", "w1:t1", "w1", "/tmp/project", "private-screen-sentinel")
			if tc.beforeStatus != "" {
				before["agent_status"] = tc.beforeStatus
			}
			before["launch_pending"] = tc.beforePending
			if tc.beforeBlocked {
				before["agent_status"] = "blocked"
			}
			f.reply("agent.get", map[string]any{"agent": before})
			after := claudeAgent(tc.afterID, tc.status, "w1:p1", "w1:t1", "w1", "/tmp/project", "private-screen-sentinel")
			after["agent"] = tc.afterType
			after["launch_pending"] = tc.pending
			f.handle("pane.send_text", func(map[string]any) any {
				if tc.lost {
					f.reply("agent.get", herdrFail{"pane_not_found", "synthetic unavailable"})
				} else {
					f.reply("agent.get", map[string]any{"agent": after})
				}
				return map[string]any{}
			})
			var logs []string
			c := &herdr.Client{Socket: f.sock, Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
			h := NewHost(c, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err := h.PromptPlatform(ctx, host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, "private-prompt-sentinel\nsecond line", true)
			submits := f.trace("pane.send_keys")
			if tc.reason == "" {
				if err != nil || len(submits) != 1 || !strings.Contains(submits[0], "enter") {
					t.Fatalf("expected one submit: err=%v calls=%v", err, submits)
				}
			} else {
				if err == nil || len(submits) != 0 {
					t.Fatalf("expected zero submits: err=%v calls=%v", err, submits)
				}
				found := false
				for _, line := range logs {
					if strings.Contains(line, "classic_prompt_refused reason="+tc.reason+" ") {
						found = true
					}
				}
				if !found {
					t.Fatalf("missing refusal reason %s", tc.reason)
				}
			}
			if tc.beforeBlocked && len(f.trace("pane.send_text")) != 0 {
				t.Fatal("blocked agent received paste")
			}
			if strings.HasPrefix(tc.reason, "before_") {
				if len(f.trace("pane.send_text", "agent.prompt")) != 0 {
					t.Fatal("unready agent received input")
				}
				if !errors.Is(err, host.ErrNotDelivered) || errors.Is(err, host.ErrNoAgent) {
					t.Fatalf("pre-paste refusal must be not delivered without no-agent fallback: %v", err)
				}
			}
			for _, line := range logs {
				for _, secret := range []string{"private-prompt-sentinel", "private-screen-sentinel", "original-session", "registered-session", "different-session"} {
					if strings.Contains(line, secret) {
						t.Fatal("diagnostic disclosed synthetic private content")
					}
				}
			}
		})
	}
}

func TestPromptTransitionRejectsMissingSnapshot(t *testing.T) {
	before := &herdr.Agent{Agent: "claude", AgentStatus: "idle"}
	if got := promptTransitionRefusal(before, nil); got != "after_no_agent" {
		t.Fatalf("unexpected reason: %s", got)
	}
}

func TestPromptStateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent *herdr.Agent
		want  string
	}{
		{"nil", nil, "no_agent"},
		{"no type", &herdr.Agent{AgentStatus: "idle"}, "no_agent"},
		{"unknown", &herdr.Agent{Agent: "claude", AgentStatus: "unknown"}, "unknown_status"},
		{"empty status", &herdr.Agent{Agent: "claude"}, "unknown_status"},
		{"blocked", &herdr.Agent{Agent: "claude", AgentStatus: "blocked"}, "blocked"},
		{"restored failure", &herdr.Agent{Agent: "claude", AgentStatus: "idle", RestoreError: "synthetic failure"}, "unavailable"},
		{"pending", &herdr.Agent{Agent: "claude", AgentStatus: "idle", LaunchPending: true}, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := promptStateRefusal(tc.agent); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestPromptRefusalMetadata(t *testing.T) {
	before := &herdr.Agent{Agent: "claude", AgentStatus: "idle"}
	after := &herdr.Agent{Agent: "claude", AgentStatus: "blocked", AgentSession: &herdr.AgentSession{Kind: "id", Value: "private-session"}}
	var got string
	logPromptRefusal(func(format string, args ...any) { got = fmt.Sprintf(format, args...) }, "after_blocked", before, after, time.Now())
	want := "classic_prompt_refused reason=after_blocked agent_type_equal=true before_session_present=false after_session_present=true session_equal=false blocked=true elapsed_ms="
	if !strings.HasPrefix(got, want) || strings.Contains(got, "private-session") {
		t.Fatalf("unexpected metadata: %s", got)
	}
	logPromptRefusal(nil, "after_no_agent", before, nil, time.Now())
}
