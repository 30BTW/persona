package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTransientRetrySwitchLegacyPut(t *testing.T) {
	st := newRecoveryStore()
	svc := newService(t, newRecoveryHub(nil), st)
	defer svc.Close()
	check := func(method, body string, want bool) {
		t.Helper()
		w := doHTTP(t, svc, method, "/api/v1/agents/triage", body)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), fmt.Sprintf(`"transient_retry":%t`, want)) {
			t.Fatalf("%s %s: got %d %s, want explicit transient_retry=%t", method, body, w.Code, w.Body, want)
		}
		t.Logf("%s %s -> %d %s", method, body, w.Code, w.Body)
	}
	check(http.MethodGet, "", false)
	for i, value := range []bool{false, true, false} {
		if i > 0 {
			check(http.MethodPut, fmt.Sprintf(`{"transient_retry":%t}`, value), value)
		}
		check(http.MethodPut, `{"enabled":true,"wake":true}`, value)
		var saved assistant.TriageSwitches
		if ok, err := st.Setting(t.Context(), "agents.triage", &saved); err != nil || !ok || saved.TransientRetry == nil || *saved.TransientRetry != value {
			t.Fatalf("stored switches = %+v, found %v, error %v, want explicit transient_retry=%t", saved, ok, err, value)
		}
		check(http.MethodGet, "", value)
	}
}

func TestTransientRetryUnsetWithTriageEnabled(t *testing.T) {
	hub, st := newRecoveryHub(nil), newRecoveryStore()
	if err := st.PutSetting(t.Context(), "agents.triage", assistant.TriageSwitches{Enabled: true, AutoContinue: true}); err != nil {
		t.Fatal(err)
	}
	c := proto.Session{MachineID: "box", SessionID: "worker", StartedByPersona: true, Status: proto.StatusDone, State: proto.StateUnread,
		TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: time.Now().UTC().Add(-time.Minute)}
	e := triggerAndWaitTriage(t, hub, st, c)
	if e.WakeAt != nil || !e.Work.WakeAt.IsZero() || len(hub.takeSends()) != 0 {
		t.Fatalf("usage reset consent enabled a transient retry: %+v", e)
	}
}

func TestRateLimitRetryCodeOnlyBackfill(t *testing.T) {
	hub, st := newRecoveryHub(nil), newRecoveryStore()
	if err := st.PutSetting(t.Context(), "agents.triage", assistant.TriageSwitches{TransientRetry: new(true)}); err != nil {
		t.Fatal(err)
	}
	c := proto.Session{MachineID: "box", SessionID: "worker", StartedByPersona: true, Status: proto.StatusDone, State: proto.StateUnread,
		TurnErrorCode: proto.TurnErrorRateLimited, UpdatedAt: time.Now().UTC().Add(-time.Minute)}
	if e := triggerAndWaitTriage(t, hub, st, c); e.WakeAt == nil || e.Work.On != proto.WaitTransient {
		t.Fatalf("no retry for the missed code-only rate limit: %+v", e)
	}
}

func TestTransientRetryOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, source, instance                     string
		assistant, started, linked, release, retry bool
	}{
		{name: "outside terminal", source: proto.SourceClaudeTerminal},
		{name: "outside desktop", source: proto.SourceClaudeDesktop},
		{name: "Codex history", source: "codex_history"},
		{name: "Codex app", source: "codex_app_server"},
		{name: "external IDE", source: proto.SourceRuntime, instance: "antigravity-desktop"},
		{name: "outside runtime", source: proto.SourceRuntime, instance: "agy"},
		{name: "unowned pane"},
		{name: "Assistant", source: proto.SourceRuntime, assistant: true, retry: true},
		{name: "managed pane", started: true, retry: true},
		{name: "managed runtime", source: proto.SourceRuntime, started: true, retry: true},
		{name: "linked terminal", source: proto.SourceClaudeTerminal, linked: true, retry: true},
		{name: "linked runtime", source: proto.SourceRuntime, instance: "agy", linked: true, retry: true},
		{name: "released during backoff", source: proto.SourceClaudeTerminal, linked: true, release: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hub, st := newRecoveryHub(nil), newWorkTurn1Store()
			ctx := t.Context()
			if err := st.PutSetting(ctx, "agents.triage", assistant.TriageSwitches{TransientRetry: new(true)}); err != nil {
				t.Fatal(err)
			}
			turn := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
			c := proto.Session{MachineID: "box", SessionID: "worker", Assistant: tc.assistant, StartedByPersona: tc.started,
				SourceKind: tc.source, SourceInstanceID: tc.instance, Capabilities: &proto.SessionCapabilities{Send: true},
				Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: turn,
				TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient}
			if tc.linked {
				seedWorkTurn1PlanTask(t, st, "task", "plan", "box", c.SessionID, assistant.PlanTask{Cwd: "/wt/1"})
			}
			hub.setSessions("box", c)
			// Run separate manager instances so the wake must revalidate persisted work.
			run := func(why string, done func(db.SessionWork) bool) db.SessionWork {
				t.Helper()
				svc := newService(t, hub, st)
				runCtx, cancel := context.WithCancel(ctx)
				stopped := make(chan struct{})
				go func() { defer close(stopped); svc.Run(runCtx) }()
				defer func() { cancel(); <-stopped; svc.Close() }()
				waitForWorkTurn1(t, why, func() bool {
					e, ok := st.workSnapshot("box", c.SessionID)
					return ok && done(e)
				})
				e, _ := st.workSnapshot("box", c.SessionID)
				return e
			}
			e := run("triage", func(e db.SessionWork) bool { return e.Work.On == proto.WaitTransient })
			scheduled := tc.retry || tc.release
			if (e.WakeAt != nil) != scheduled || !e.Work.WakeAt.IsZero() != scheduled || len(hub.takeSends()) != 0 {
				t.Fatalf("wake = %v, want scheduled = %v", e.WakeAt, scheduled)
			}
			if tc.release {
				if err := st.ReleaseTodoAgent(ctx, "task", "box", c.SessionID, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			// Also simulate an old manager having scheduled a now-ineligible session.
			due := time.Now().UTC().Add(-time.Second)
			e.WakeAt, e.Work.WakeAt = &due, due
			if err := st.PutSessionWork(ctx, e); err != nil {
				t.Fatal(err)
			}
			e = run("due retry", func(e db.SessionWork) bool { return e.WakeAt == nil })
			sends := hub.takeSends()
			if !e.Work.WakeAt.IsZero() || !tc.retry && len(sends) != 0 {
				t.Fatalf("unexpected pending wake or send: %+v, %+v", e, sends)
			}
			if tc.retry && (len(sends) != 1 || sends[0]["session_id"] != c.SessionID ||
				!strings.Contains(fmt.Sprint(sends[0]["message_source"]), proto.SourceAutoContinue)) {
				t.Fatalf("expected one automatic continuation, got %+v", sends)
			}
		})
	}
}
