package rolepipeline

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSameStagePathNormalizesWindowsVariants(t *testing.T) {
	const winPath = `E:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`
	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{name: "windows exact", a: winPath, b: winPath, want: true},
		{name: "windows lowercase and trailing backslash", a: winPath, b: `e:\ai_data\personahome\workspace\task-todo_ea038e7951b00201\`, want: true},
		{name: "windows forward slashes", a: winPath, b: `E:/AI_Data/PersonaHome/workspace/task-todo_ea038e7951b00201`, want: true},
		{name: "windows verbatim extended prefix", a: winPath, b: `\\?\E:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`, want: true},
		{name: "windows UNC extended prefix", a: `\\server\share\task`, b: `\\?\UNC\SERVER\SHARE\task\`, want: true},
		{name: "windows sibling differs", a: winPath, b: winPath + `_other`, want: false},
		{name: "unix exact", a: "/home/dev/workspace/task-1", b: "/home/dev/workspace/task-1/", want: true},
		{name: "unix case sensitive", a: "/home/dev/Workspace/task-1", b: "/home/dev/workspace/task-1", want: false},
		{name: "empty paths never match", a: "", b: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameStagePath(tc.a, tc.b); got != tc.want {
				t.Fatalf("SameStagePath(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestWindowsPathVariantsReuseWorktreeAndProvenanceOnRework(t *testing.T) {
	const (
		implCwd   = `E:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`
		reviewCwd = `\\?\e:\ai_data\personahome\workspace\task-todo_ea038e7951b00201\`
	)
	p := &assistantwire.RolePipeline{
		TodoID:  "todo_ea038e7951b00201",
		Current: 0,
		State:   assistantwire.RolePipelineStateRework,
		Stages: []assistantwire.RolePipelineStage{
			{ID: "s0", Role: "@dev", Prompt: "implement", Worktree: true},
			{ID: "s1", Role: "@review", Prompt: "review", ReadOnly: true},
		},
		StageSessions: []assistantwire.RolePipelineStageSession{
			{StageIndex: 0, MachineID: "windows-local", SessionID: "impl-1", Agent: "codex", Cwd: implCwd, Worktree: true},
			{StageIndex: 1, MachineID: "windows-local", SessionID: "review-1", Agent: "codex", Cwd: reviewCwd, ReadOnly: true},
		},
		Delivery: &assistantwire.RoleStageDelivery{
			Key:    "rework-1",
			Target: assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "windows-local", Cwd: reviewCwd, Worktree: true},
		},
	}

	// LiveStageSession must preserve Worktree=true when cwd differs only by Windows spelling.
	liveImpl := LiveStageSession(p, "windows-local", "impl-1", "codex", reviewCwd)
	if !liveImpl.Worktree {
		t.Fatalf("LiveStageSession cleared Worktree on equivalent Windows path: %+v", liveImpl)
	}
	movedImpl := LiveStageSession(p, "windows-local", "impl-1", "codex", implCwd+`_other`)
	if movedImpl.Worktree {
		t.Fatalf("LiveStageSession kept Worktree on sibling Windows path: %+v", movedImpl)
	}

	// WriterFor must recognize Stage 0 as the writer of Stage 1's Windows checkout.
	prev := p.StageSessions[1]
	writer, same := WriterFor(p, prev)
	if !same || writer.SessionID != "impl-1" || !writer.Worktree {
		t.Fatalf("WriterFor = (%+v, %t), want impl-1 sameCheckout=true", writer, same)
	}

	// PrepareWorkspace must reuse the existing worktree instead of creating a nested one.
	created := 0
	var saved *assistantwire.RolePipeline
	host := stubDeliveryHost{
		load: func(context.Context) (*assistantwire.RolePipeline, error) { return Clone(p), nil },
		save: func(_ context.Context, cur *assistantwire.RolePipeline, _ int64, _ time.Time) (*assistantwire.RolePipeline, error) {
			saved = Clone(cur)
			return saved, nil
		},
	}
	gotCwd, err := PrepareWorkspace(t.Context(), host, p, prev, func() (string, error) {
		created++
		return implCwd + `\nested`, nil
	})
	if err != nil {
		t.Fatalf("PrepareWorkspace: %v", err)
	}
	if created != 0 || !SameStagePath(gotCwd, implCwd) {
		t.Fatalf("PrepareWorkspace created=%d cwd=%q, want reuse of %q", created, gotCwd, implCwd)
	}

	// HandoffDraft must retain writer permission provenance across Windows casing/prefix differences.
	lookup := func(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
		if machine == "windows-local" && session == "impl-1" {
			return assistantwire.ResolvedLaunchWire{
				Machine:    "windows-local",
				Runtime:    "codex",
				Todo:       string(p.TodoID),
				Workdir:    `E:/AI_Data/PersonaHome/workspace/task-todo_ea038e7951b00201`,
				Capability: "full",
				LegacyMode: proto.ModeBypass,
			}, true
		}
		return assistantwire.ResolvedLaunchWire{}, false
	}
	draft, _, _ := HandoffDraft(p, p.Stages[0], prev, "", "", lookup)
	if draft.Capability != "full" || draft.LegacyPermissionMode != proto.ModeBypass {
		t.Fatalf("HandoffDraft lost bypass provenance across Windows path variant: %+v", draft)
	}
}

type stubDeliveryHost struct {
	DeliveryHost
	load func(context.Context) (*assistantwire.RolePipeline, error)
	save func(context.Context, *assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error)
}

func (s stubDeliveryHost) Load(ctx context.Context) (*assistantwire.RolePipeline, error) {
	return s.load(ctx)
}

func (s stubDeliveryHost) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return s.save(ctx, p, expected, now)
}
