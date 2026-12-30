package local

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type removalCheckHost struct {
	testHost
	inUse bool
	calls []string
}

func (h *removalCheckHost) AgentRunningIn(dir string) (string, string, bool) {
	h.calls = append(h.calls, dir)
	if h.inUse {
		return "agent-1", dir, true
	}
	return "", "", false
}

func TestAgentWorktreeRemovalRefusalJSON(t *testing.T) {
	dir := t.TempDir()
	base := proto.WorktreeStatus{Worktree: true, Ours: true, Root: dir, Path: dir}
	cases := []struct {
		name, code, message string
		st                  proto.WorktreeStatus
		inUse, del, force   bool
		wantCalls           int
		data                string
	}{
		{"not ours", "not_our_worktree", "this folder is not a worktree Persona made", proto.WorktreeStatus{Worktree: true, Ours: false, Root: dir, Path: dir}, false, false, false, 0, `{"delivered":"none"}`},
		{"in use", "worktree_in_use", "an agent still runs in this worktree", base, true, false, false, 1, `{"delivered":"none"}`},
		{"in use even forced", "worktree_in_use", "an agent still runs in this worktree", base, true, false, true, 1, `{"delivered":"none"}`},
		{"dirty", "worktree_dirty", "the worktree has uncommitted changes", func() proto.WorktreeStatus { s := base; s.Dirty = 1; return s }(), false, false, false, 1, `{"delivered":"none","dirty":1}`},
		{"unmerged", "worktree_unmerged", "the branch has commits that are not on the main branch", func() proto.WorktreeStatus { s := base; s.Unmerged = 2; s.MainBranch = "main"; return s }(), false, true, false, 1, `{"delivered":"none","main_branch":"main","unmerged":2}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := &removalCheckHost{inUse: tc.inUse}
			s := New(new(State), t.TempDir(), t.TempDir(), nil, false, host)
			err := s.CheckAgentWorktreeRemoval(tc.st, dir, tc.del, tc.force)
			if err == nil {
				t.Fatal("want error")
			}
			if len(host.calls) != tc.wantCalls {
				t.Fatalf("agent checks = %v, want %d calls", host.calls, tc.wantCalls)
			}
			b, _ := json.Marshal(err)
			var got struct {
				Code, Message string
				Data          json.RawMessage
			}
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			if got.Code != tc.code || got.Message != tc.message || string(got.Data) != tc.data {
				t.Fatalf("code=%s msg=%s data=%s", got.Code, got.Message, got.Data)
			}
		})
	}
	host := &removalCheckHost{}
	s := New(new(State), t.TempDir(), t.TempDir(), nil, false, host)
	dirty := base
	dirty.Dirty, dirty.Unmerged = 1, 2
	if err := s.CheckAgentWorktreeRemoval(dirty, dir, true, true); err != nil {
		t.Fatalf("force: %v", err)
	}
	if len(host.calls) != 1 {
		t.Fatalf("agent checks = %v, want one", host.calls)
	}
}
