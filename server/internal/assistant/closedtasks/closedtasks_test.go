package closedtasks

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// agentRow is one Agent of a to-do, as the root's EachTaskFolder hands it over.
type agentRow struct {
	todo    string
	closed  time.Time
	machine string
	folder  string
}

// testHost is a Host on a platformtest.FakeBase with the to-dos' Agents given as rows, recording each worktree.reclaim
// call and answering it with answer.
type testHost struct {
	*platformtest.FakeBase
	rows   []agentRow
	mu     sync.Mutex
	calls  []map[string]string
	answer func(path string) (any, error)
}

func (h *testHost) ManagerIdentity() string { return "assistant" }

func (h *testHost) EachTaskFolder(fn func(todo string, closed time.Time, machine, folder string)) {
	for _, r := range h.rows {
		fn(r.todo, r.closed, r.machine, r.folder)
	}
}

func (h *testHost) CleanupBackendWorkspace(context.Context, string, string, bool, bool, ...time.Time) (*taskworkspace.Record, error) {
	return nil, errors.New("no backend workspaces here")
}

func (h *testHost) asked() []map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]map[string]string(nil), h.calls...)
}

func newHost(t *testing.T, ttlHours *int, answer func(path string) (any, error), rows ...agentRow) *testHost {
	t.Helper()
	h := &testHost{FakeBase: platformtest.NewBase(t), rows: rows, answer: answer}
	h.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: ttlHours}})
	h.SetDevices(assistantwire.Device{ID: "box", Reachable: true}, assistantwire.Device{ID: "away", Reachable: false})
	h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		if method != methodReclaim {
			return nil, errors.New("unexpected " + method)
		}
		raw, _ := json.Marshal(params)
		var p map[string]string
		_ = json.Unmarshal(raw, &p)
		p["machine"] = machine
		h.mu.Lock()
		h.calls = append(h.calls, p)
		h.mu.Unlock()
		return h.answer(p["path"])
	})
	return h
}

func hours(n int) *int { return &n }

func removed(path string) (any, error) {
	return proto.WorktreeReclaimed{Removed: true, Path: path}, nil
}

// Off when unset or zero; on, only tasks closed at least the TTL ago are asked about, each folder once, with the
// task's own branch.
func TestReclaimOnlyAfterTheTTL(t *testing.T) {
	now := time.Now()
	old, recent := now.Add(-73*time.Hour), now.Add(-time.Hour)
	for _, ttl := range []*int{nil, hours(0)} {
		h := newHost(t, ttl, removed, agentRow{"old", old, "box", "/w/task-old"})
		reclaimWorktrees(t.Context(), h, now, settledFolders{})
		if got := h.asked(); len(got) != 0 {
			t.Fatalf("ttl %v: asked %v", ttl, got)
		}
	}
	h := newHost(t, hours(72), removed,
		agentRow{"old", old, "box", "/w/task-old"},
		agentRow{"old", old, "box", "/w/task-old/"}, // the same folder once
		agentRow{"old", old, "box", ""},             // no folder
		agentRow{"old", old, "box", "relative"},     // not a path on the node
		agentRow{"recent", recent, "box", "/w/task-recent"},
		agentRow{"open", time.Time{}, "box", "/w/task-open"},
	)
	settled := settledFolders{}
	reclaimWorktrees(t.Context(), h, now, settled)
	got := h.asked()
	if len(got) != 1 || got[0]["path"] != "/w/task-old" || got[0]["branch"] != "task/old" || got[0]["machine"] != "box" {
		t.Fatalf("asked %v", got)
	}
	reclaimWorktrees(t.Context(), h, now, settled)
	if got := h.asked(); len(got) != 1 {
		t.Fatalf("asked again after removal: %v", got)
	}
}

// A folder an open to-do's Agent works in, or under, on the same computer is never asked about.
func TestReclaimSkipsFoldersOfOpenTodos(t *testing.T) {
	now := time.Now()
	old := now.Add(-100 * time.Hour)
	h := newHost(t, hours(48), removed,
		agentRow{"old", old, "box", "/w/shared"},
		agentRow{"old", old, "box", "/w/alone"},
		agentRow{"old", old, "box", "/w/other-machine"},
		agentRow{"rework", time.Time{}, "box", "/w/shared/web"},
		agentRow{"elsewhere", time.Time{}, "laptop", "/w/other-machine"},
	)
	reclaimWorktrees(t.Context(), h, now, settledFolders{})
	got := h.asked()
	if len(got) != 2 || got[0]["path"] != "/w/alone" || got[1]["path"] != "/w/other-machine" {
		t.Fatalf("asked %v", got)
	}
}

// A refusal that cannot change is remembered; one that may change is asked again next pass; an unreachable computer
// is not asked; a to-do reopened is forgotten.
func TestReclaimRemembersOnlyFinalAnswers(t *testing.T) {
	now := time.Now()
	old := now.Add(-100 * time.Hour)
	answers := map[string]error{
		"/w/not-ours":  &rpc.Error{Code: "not_our_worktree", Message: "this folder is not a worktree Persona made"},
		"/w/other":     &rpc.Error{Code: "reclaim_branch", Message: "the worktree is on another branch"},
		"/w/old-node":  errors.New("unknown method worktree.reclaim"),
		"/w/dirty":     &rpc.Error{Code: "reclaim_dirty", Message: "changes"},
		"/w/unpushed":  &rpc.Error{Code: "reclaim_unpushed", Message: "unpushed"},
		"/w/terminals": &rpc.Error{Code: "reclaim_busy_process", Message: "a process"},
		"/w/timeout":   context.DeadlineExceeded,
	}
	var rows []agentRow
	for path := range answers {
		rows = append(rows, agentRow{"old", old, "box", path})
	}
	rows = append(rows, agentRow{"away", old, "away", "/w/away"})
	h := newHost(t, hours(24), func(path string) (any, error) { return nil, answers[path] }, rows...)
	settled := settledFolders{}
	reclaimWorktrees(t.Context(), h, now, settled)
	if got := h.asked(); len(got) != len(answers) {
		t.Fatalf("first pass asked %d, want %d: %v", len(got), len(answers), got)
	}
	reclaimWorktrees(t.Context(), h, now, settled)
	again := map[string]bool{}
	for _, c := range h.asked()[len(answers):] {
		again[c["path"]] = true
		if c["machine"] == "away" {
			t.Fatal("asked an unreachable computer")
		}
	}
	for path, err := range answers {
		var re *rpc.Error
		changeable := !errors.As(err, &re) && path != "/w/old-node" || errors.As(err, &re) && re.Code != "not_our_worktree" && re.Code != "reclaim_branch"
		if again[path] != changeable {
			t.Errorf("%s asked again: %v, want %v", path, again[path], changeable)
		}
	}
	h.rows = nil // every to-do reopened or deleted
	reclaimWorktrees(t.Context(), h, now, settled)
	if len(settled) != 0 {
		t.Fatalf("settled kept %v", settled)
	}
}

// Run makes a pass after its first delay: the worktrees and the backend workspaces' cleanup both.
func TestRunPassesAfterTheFirstDelay(t *testing.T) {
	old := time.Now().Add(-100 * time.Hour)
	asked := make(chan string, 1)
	h := newHost(t, hours(1), func(path string) (any, error) {
		asked <- path
		return removed(path)
	}, agentRow{"old", old, "box", "/w/task-old"})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); Run(ctx, h, time.Millisecond) }()
	select {
	case path := <-asked:
		if path != "/w/task-old" {
			t.Fatalf("asked about %s", path)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no pass within 10 s")
	}
	cancel()
	<-done
}

func TestPathWithin(t *testing.T) {
	for _, c := range []struct {
		p, dir string
		want   bool
	}{
		{"/w/a", "/w/a", true}, {"/w/a/b", "/w/a", true}, {"/w/ab", "/w/a", false}, {"/w", "/w/a", false}, {"/w/a", "", false},
	} {
		if got := pathWithin(c.p, c.dir); got != c.want {
			t.Errorf("pathWithin(%q, %q) = %v", c.p, c.dir, got)
		}
	}
}
