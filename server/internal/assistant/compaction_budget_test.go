package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompactionEscalationAndOutputTruncationInDigestAndHandoff(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.devices = append(f.devices, Device{ID: "mac", Name: "Mac", Online: true, Reachable: true})
	now := time.Now().UTC()
	f.sessions["mac"] = []proto.Session{
		{SessionID: "worker-272k", MachineID: "mac", Status: proto.StatusIdle, UpdatedAt: now},
	}
	s := newTestService(t, f)
	listRows(s, "mac", f.sessions["mac"])

	todo := Todo{
		ID:        "todo_compact_1",
		Title:     "Investigate failing CI suite",
		CreatedAt: now,
		Agents: []TodoAgent{
			{MachineID: "mac", SessionID: "worker-272k", Title: "worker", LinkedAt: now},
		},
		Supervision: &Supervision{
			Round:      1,
			Supervisor: "conv1",
			State:      todobook.ReviewPending,
			AutoReview: &AutoReview{
				Round:    1,
				State:    autoBlocking,
				Count:    3,
				Blocking: 1,
				Findings: "HEAD_FINDING: bad index\n" + strings.Repeat("middle noisy diff line\n", 300) + "TAIL_FINDING: fix migration.sql",
			},
		},
	}
	putTodo(s, todo)

	// Two separate compaction episodes on the worker should trigger checkpoint-handoff advice.
	s.compactionCycles.ObserveSession("mac", "worker-272k", true, now)
	s.compactionCycles.ObserveSession("mac", "worker-272k", false, now.Add(time.Minute))
	s.compactionCycles.ObserveSession("mac", "worker-272k", true, now.Add(2*time.Minute))

	longDetail := "HEAD_DETAIL: starting run\n" + strings.Repeat("repeated diagnostic log entry\n", 250) + "TAIL_DETAIL: panicked on exit"
	e, ok := s.digestEntry(ctx, superviseSignal{
		Todo:   todo.ID,
		Kind:   supervisequeue.SigReview,
		Detail: longDetail,
		At:     now,
	}, "")
	if !ok {
		t.Fatal("digestEntry returned ok=false")
	}
	if len(e.Detail) > agentdelivery.DefaultDiagnosticExcerptBytes {
		t.Fatalf("e.Detail exceeded budget: %d > %d", len(e.Detail), agentdelivery.DefaultDiagnosticExcerptBytes)
	}
	for _, want := range []string{"HEAD_DETAIL:", "TAIL_DETAIL:", "Compaction cycle escalation:", "compacted 2 time(s)"} {
		if !strings.Contains(e.Detail, want) {
			t.Errorf("e.Detail missing %q:\n%s", want, e.Detail)
		}
	}
	rendered := s.renderQueuedDigest(ctx, s.settings(ctx).Main, []prompts.SuperviseEntry{e})
	const lastFinding = "TAIL_FINDING: fix migration.sql"
	head, tail := strings.Index(rendered, "HEAD_FINDING:"), strings.Index(rendered, lastFinding)
	if head < 0 || tail <= head || tail+len(lastFinding)-head > 4000 {
		t.Fatalf("rendered findings lost the head or tail, or exceeded the budget:\n%s", rendered)
	}

	handoffText := handoffResultDetail(&taskHandoff{
		ArtifactRef: "/tmp/artifacts/diag-report.log",
		Result:      "received",
		Detail:      "HEAD_HANDOFF: schema ready\n" + strings.Repeat("verbose table dump\n", 300) + "TAIL_HANDOFF: verify complete",
		Target: taskHandoffTarget{
			TodoID: "todo_child",
			Title:  "Child task",
			Check:  "schema verified",
		},
	})
	if !strings.Contains(handoffText, "HEAD_HANDOFF:") || !strings.Contains(handoffText, "TAIL_HANDOFF:") ||
		!strings.Contains(handoffText, "/tmp/artifacts/diag-report.log") {
		t.Fatalf("handoffResultDetail missing head/tail/artifact notice:\n%s", handoffText)
	}
}
