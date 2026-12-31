package taskapp

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeArtifactStore struct {
	platform.Store
	repos    map[string]repository.TaskSet
	receipts map[string][]string
	repoErr  error
}

func (f *fakeArtifactStore) TodoRepositories(_ context.Context, id string) (repository.TaskSet, error) {
	if f.repoErr != nil {
		return repository.TaskSet{}, f.repoErr
	}
	return f.repos[id], nil
}

func (f *fakeArtifactStore) TodoRepositoryLinkReceipts(_ context.Context, id string) ([]string, error) {
	return f.receipts[id], nil
}

func TestArtifactImportTrackerDedupAndReeval(t *testing.T) {
	const (
		pr1 = "https://github.com/example/project/pull/17"
		pr2 = "https://github.com/example/project/pull/18"
	)
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	var tracker ArtifactImportTracker
	tracker.SetClock(func() time.Time { return now }, 2*time.Minute, 15*time.Minute)

	turn1 := now.Add(-time.Minute)
	runs := 0
	var seenPending [][]string
	run := func(_ context.Context, pending []string) error {
		runs++
		seenPending = append(seenPending, slices.Clone(pending))
		return nil
	}

	// Same (todo, machine, session, turnAt, urls) across 5 consecutive passes runs once.
	for range 5 {
		if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_1", "workstation-a", "s1", turn1, []string{pr1}, run); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if runs != 1 {
		t.Fatalf("runs = %d, want 1", runs)
	}

	// Different URL ordering or casing on the same turn stays deduplicated.
	if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_1", "workstation-a", "s1", turn1, []string{"https://GITHUB.com/Example/Project/pull/17/"}, run); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("canonical duplicate ran again: runs = %d, want 1", runs)
	}

	// A new PR URL on the same turn immediately re-evaluates.
	if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_1", "workstation-a", "s1", turn1, []string{pr1, pr2}, run); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if runs != 2 {
		t.Fatalf("new URL did not trigger evaluation: runs = %d, want 2", runs)
	}

	// Advancing TurnAt immediately re-evaluates even with the same URLs.
	turn2 := turn1.Add(30 * time.Second)
	if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_1", "workstation-a", "s1", turn2, []string{pr1, pr2}, run); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if runs != 3 {
		t.Fatalf("new turn did not trigger evaluation: runs = %d, want 3", runs)
	}
	if len(seenPending) != 3 {
		t.Fatalf("seenPending count = %d, want 3", len(seenPending))
	}
}

func TestArtifactImportTrackerSkipsAlreadyPersistedLinksAndReceipts(t *testing.T) {
	const (
		savedPR   = "https://github.com/example/project/pull/17"
		receiptPR = "https://github.com/example/project/pull/18"
		newPR     = "https://github.com/example/project/pull/19"
	)
	st := &fakeArtifactStore{
		repos: map[string]repository.TaskSet{
			"todo_1": {
				Repositories: []repository.TaskRepository{
					{Links: []repository.TaskLink{{Kind: "pull_request", CanonicalURL: savedPR, Role: repository.LinkRoleDelivery}}},
				},
			},
		},
		receipts: map[string][]string{
			"todo_1": {receiptPR},
		},
	}
	turn := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)

	// Already bound or receipted URLs require 0 remote ownership checks.
	var tracker ArtifactImportTracker
	runs := 0
	if err := tracker.ImportArtifactURLs(t.Context(), st, "todo_1", "workstation-a", "s1", turn, []string{savedPR, receiptPR}, func(_ context.Context, _ []string) error {
		runs++
		return nil
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if runs != 0 {
		t.Fatalf("persisted links invoked ownership check %d times, want 0", runs)
	}

	// Mixed list only passes the new unverified URL to the ownership check.
	var checked []string
	if err := tracker.ImportArtifactURLs(t.Context(), st, "todo_1", "workstation-a", "s1", turn.Add(time.Second), []string{savedPR, receiptPR, newPR}, func(_ context.Context, pending []string) error {
		runs++
		checked = slices.Clone(pending)
		return nil
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if runs != 1 || !slices.Equal(checked, []string{newPR}) {
		t.Fatalf("runs=%d checked=%v, want runs=1 checked=[%s]", runs, checked, newPR)
	}
}

func TestArtifactImportTrackerTransientTimeoutAndGhUnavailableCooldown(t *testing.T) {
	const (
		pr1      = "https://github.com/example/project/pull/21"
		pr2      = "https://github.com/example/project/pull/22"
		gitlabMR = "https://gitlab.example.com/team/app/-/merge_requests/9"
	)
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	var tracker ArtifactImportTracker
	tracker.SetClock(func() time.Time { return now }, 2*time.Minute, 15*time.Minute)
	turn := now.Add(-time.Minute)

	// 1. Transient timeout backs off during cooldown and retries once cooldown expires.
	attempts := 0
	err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_t", "workstation-a", "s1", turn, []string{pr1}, func(context.Context, []string) error {
		attempts++
		if attempts == 1 {
			return context.DeadlineExceeded
		}
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || attempts != 1 {
		t.Fatalf("first attempt: err=%v attempts=%d, want DeadlineExceeded/1", err, attempts)
	}

	// Within retry cooldown: skipped cleanly with nil error.
	now = now.Add(time.Minute)
	if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_t", "workstation-a", "s1", turn, []string{pr1}, func(context.Context, []string) error {
		attempts++
		return nil
	}); err != nil || attempts != 1 {
		t.Fatalf("cooldown skip failed: err=%v attempts=%d", err, attempts)
	}

	// After retry cooldown: retries and succeeds, then settles.
	now = now.Add(2 * time.Minute)
	if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_t", "workstation-a", "s1", turn, []string{pr1}, func(context.Context, []string) error {
		attempts++
		return nil
	}); err != nil || attempts != 2 {
		t.Fatalf("post-cooldown retry failed: err=%v attempts=%d", err, attempts)
	}
	now = now.Add(10 * time.Minute)
	if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_t", "workstation-a", "s1", turn, []string{pr1}, func(context.Context, []string) error {
		attempts++
		return nil
	}); err != nil || attempts != 2 {
		t.Fatalf("settled turn re-ran: err=%v attempts=%d", err, attempts)
	}

	// 2. CodeNotSignedIn / CodeNoGh cools down the machine across turns & tasks for GitHub PRs,
	// without blocking non-GitHub links or retrying until unavailable cooldown elapses.
	authCalls := 0
	authErr := &rpc.Error{Code: proto.CodeNotSignedIn, Message: "gh is not signed in on this machine"}
	err = tracker.ImportArtifactURLs(t.Context(), nil, "todo_a", "workstation-b", "s1", turn, []string{pr1}, func(context.Context, []string) error {
		authCalls++
		return authErr
	})
	if !errors.Is(err, authErr) || authCalls != 1 {
		t.Fatalf("auth failure first call: err=%v calls=%d", err, authCalls)
	}

	// Same task, another task, or a new turn on workstation-b during cooldown: skipped for GitHub PRs.
	now = now.Add(5 * time.Minute)
	for _, tc := range []struct {
		todo string
		turn time.Time
		url  string
	}{
		{"todo_a", turn, pr1},
		{"todo_a", turn.Add(time.Minute), pr2},
		{"todo_b", turn.Add(2 * time.Minute), pr2},
	} {
		if err := tracker.ImportArtifactURLs(t.Context(), nil, tc.todo, "workstation-b", "s2", tc.turn, []string{tc.url}, func(context.Context, []string) error {
			authCalls++
			return nil
		}); err != nil {
			t.Fatalf("expected cooldown skip for %+v, got err=%v", tc, err)
		}
	}
	if authCalls != 1 {
		t.Fatalf("unsigned machine was queried during cooldown: calls=%d, want 1", authCalls)
	}

	// Non-GitHub MR on the same machine is NOT blocked by GitHub gh auth cooldown.
	nonGHCalls := 0
	if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_b", "workstation-b", "s2", turn.Add(3*time.Minute), []string{gitlabMR}, func(context.Context, []string) error {
		nonGHCalls++
		return nil
	}); err != nil || nonGHCalls != 1 {
		t.Fatalf("non-GitHub candidate blocked by gh cooldown: calls=%d err=%v", nonGHCalls, err)
	}

	// After unavailable cooldown expires, GitHub PR lookup resumes on that machine.
	now = now.Add(11 * time.Minute)
	if err := tracker.ImportArtifactURLs(t.Context(), nil, "todo_a", "workstation-b", "s1", turn, []string{pr1}, func(context.Context, []string) error {
		authCalls++
		return nil
	}); err != nil || authCalls != 2 {
		t.Fatalf("machine did not recover after unavailable cooldown: calls=%d err=%v", authCalls, err)
	}
}
