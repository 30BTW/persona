package integration_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// The durable turn, task, queue, and profile are shared across manager lifetimes.
// The node runs only in memory and reports the recipient of every send.
func TestIndependentFollowupAcrossRestart(t *testing.T) {
	const review = "reviewer"
	for _, tc := range []struct {
		name, source, want     string
		before, busy, disabled bool
	}{
		{name: "pending after restart", want: review},
		{name: "busy before restart", want: review, busy: true},
		{name: "before opt-in", want: rewoundChat, before: true},
		{name: "legacy false", want: rewoundChat, disabled: true},
		{name: "explicit assignment", source: "explicit", want: rewoundChat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopTest(t, func(t *testing.T, w *stopWorld) {
				at := time.Now().UTC()
				profile := map[string]any{"machine_id": "server", "main": rewoundChat, "auto_supervision_mode": "outcomes",
					"main_supervises_own_tasks": false, "background_supervisor": review, "background_supervisor_machine_id": "server", "background_supervisor_at": at}
				if !tc.disabled {
					profile["independent_supervision_since"] = at.Add(-time.Minute)
				}
				w.st.seedSetting("assistant", profile)
				w.st.supervision[0].SupervisorSource = tc.source
				if tc.before {
					w.st.todos[0].CreatedAt = at.Add(-time.Hour)
				}
				row := proto.Session{SessionID: review, MachineID: "server", Assistant: true, Launcher: "claude", Agent: "claude", Status: proto.StatusIdle}
				if tc.busy {
					row.Status = proto.StatusWorking
					row.State = proto.StateWorking
				}
				w.hub.sessions = append(w.hub.sessions, row)
				if tc.busy {
					w.life(func(svc *assistant.Service) {
						w.passes(svc)
						if n := queueLenFor(w.st, review); n != 1 || w.stops() != 0 {
							t.Fatalf("busy reviewer has %d queued, %d sent", n, w.stops())
						}
					})
					row.Status, row.State = proto.StatusIdle, proto.StateIdle
					w.hub.sessions[len(w.hub.sessions)-1] = row
				}
				w.life(func(svc *assistant.Service) { w.passes(svc); w.passes(svc) })
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				w.wantStops(1, "after the last restart")
				for _, send := range w.hub.snapshotSends() {
					if strings.Contains(send.Text, stopReason) && send.SessionID != tc.want {
						t.Fatalf("stop went to %s, want %s", send.SessionID, tc.want)
					}
				}
				if queueLenFor(w.st, review) != 0 || queueLenFor(w.st, rewoundChat) != 0 {
					t.Fatal("delivery left a second wake behind")
				}
			})
		})
	}
}
