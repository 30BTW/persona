package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
)

func TestDraftPROwnershipReadsAuthenticatedAuthor(t *testing.T) {
	for _, tc := range []struct {
		name, author, viewer, state string
		draft, lookupFails, own     bool
	}{
		{"own", "contributor", "contributor", "open", true, false, true},
		{"case insensitive", "Contributor", "contributor", "open", true, false, true},
		{"other author", "someone-else", "contributor", "open", true, false, false},
		{"missing author", "contributor", "", "open", true, false, false},
		{"missing viewer", "contributor", "", "open", true, false, false},
		{"identity unavailable", "contributor", "", "open", true, true, false},
		{"ready", "contributor", "contributor", "open", false, false, false},
		{"closed", "contributor", "contributor", "closed", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identityReads := 0
			forge := githubForge{via: func(_ context.Context, path string, out any) (bool, error) {
				body := ""
				switch path {
				case "/repos/example/app/pulls/12":
					body = fmt.Sprintf(`{"state":%q,"draft":%t,"user":{"login":%q},"head":{"sha":"head-a"}}`, tc.state, tc.draft, tc.author)
				case "/user":
					identityReads++
					if tc.lookupFails {
						return true, errors.New("identity unavailable")
					}
					body = fmt.Sprintf(`{"login":%q}`, tc.viewer)
				case "/repos/example/app/pulls/12/reviews?per_page=100":
					body = `[]`
				case "/repos/example/app/commits/head-a/status":
					body = `{"total_count":0}`
				case "/repos/example/app/commits/head-a/check-runs?per_page=100&filter=latest":
					body = `{"check_runs":[]}`
				default:
					t.Fatalf("unexpected forge read: %s", path)
				}
				return true, json.Unmarshal([]byte(body), out)
			}}
			got, err := forge.PRStatus(t.Context(), "example/app", 12)
			if err != nil || got.Own != tc.own || got.Draft != tc.draft || got.State != tc.state {
				t.Fatalf("ownership/facts = %+v, %v; want own=%v", got, err, tc.own)
			}
			wantReads := 0
			if tc.draft && tc.state == "open" && tc.author != "" {
				wantReads = 1
			}
			if identityReads != wantReads {
				t.Fatalf("identity reads = %d; want %d", identityReads, wantReads)
			}
		})
	}
}

func pendingDraftPR(s *Service, id, url string) (superviseSignal, bool) {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	g, ok := s.supervise.pending[(superviseSignal{Todo: id, Kind: sigDraftPR, PRURL: url}).id()]
	return g, ok
}

// TestDraftPRFactsStayButSupervisorIsNotWoken: own draft facts still update the task (board, stage, waits),
// while repeated head pushes no longer emit a supervisor signal (#draft-pr-noise).
func TestDraftPRFactsStayButSupervisorIsNotWoken(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		draft, own  bool
		head        string
		parked      bool
	}{
		{"own draft", "open", true, true, "head-a", false},
		{"parked own draft", "open", true, true, "head-a", true},
		{"other or unknown author", "open", true, false, "head-a", true},
		{"ready", "open", false, true, "head-a", true},
		{"closed", "closed", true, true, "head-a", false},
		{"merged", "merged", true, true, "head-a", false},
		{"missing head", "open", true, true, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, task := newPRConflictTask(t, nil)
			if tc.parked {
				if _, err := reviewErr(s, task.ID, mergePark(task.PRURL)); err != nil {
					t.Fatal(err)
				}
			}
			s.deploy.forge = &statusForge{status: stages.TodoPRStatus{State: tc.state, Draft: tc.draft, Own: tc.own, HeadOID: tc.head}}
			s.sweepPRStatuses(t.Context(), time.Now())
			if g, ok := pendingDraftPR(s, task.ID, task.PRURL); ok {
				t.Fatalf("draft signal still queued: %+v", g)
			}
			sendPendingPRConflicts(t, s)
			if notices := hub.notices(); len(notices) != 0 {
				t.Fatalf("own-draft noise notified the supervisor: %q", notices)
			}
			got := todoNow(s, task.ID)
			if tc.draft && triageWaitingForMerge(listedTodo{Todo: got}, "unread", time.Now()) {
				t.Fatal("a draft entered Waiting for merge")
			}
			if tc.draft && got.PRStatus == nil {
				t.Fatal("draft facts were not retained for the board and wait checks")
			}
			if got.DoneAt != nil || tc.parked && got.Supervision.State != todobook.ReviewParked {
				t.Fatal("draft detection accepted the task or changed its parking")
			}
		})
	}
}

// TestDraftPRNewHeadDoesNotWakeSupervisor covers the high-frequency draft-and-deploy loop: every head update keeps
// the latest facts but produces no supervisor turn.
func TestDraftPRNewHeadDoesNotWakeSupervisor(t *testing.T) {
	s, hub, task := newPRConflictTask(t, nil)
	for i, head := range []string{"head-a", "head-b", "head-c"} {
		status := stages.TodoPRStatus{URL: task.PRURL, State: "open", Draft: true, Own: true, HeadOID: head, CheckedAt: time.Now()}
		if err := s.applyPRStatus(t.Context(), task, status); err != nil {
			t.Fatal(err)
		}
		if g, ok := pendingDraftPR(s, task.ID, task.PRURL); ok {
			t.Fatalf("head %s at pass %d queued a draft signal: %+v", head, i, g)
		}
	}
	sendPendingPRConflicts(t, s)
	if notices := hub.notices(); len(notices) != 0 {
		t.Fatalf("head pushes woke the supervisor: %q", notices)
	}
	got := todoNow(s, task.ID)
	if got.PRStatus == nil || got.PRStatus.HeadOID != "head-c" {
		t.Fatalf("latest head facts were not retained: %+v", got.PRStatus)
	}
}

// TestDraftPRLegacyQueuedSignalIsRetired: a signal queued by an older build must be moot on revalidation and must
// never be delivered, including after a restart or a changed head.
func TestDraftPRLegacyQueuedSignalIsRetired(t *testing.T) {
	for _, changed := range []string{"same", "new head", "ready", "closed", "unlinked", "completed", "stale"} {
		t.Run(changed, func(t *testing.T) {
			s, hub, task := newPRConflictTask(t, nil)
			status := stages.TodoPRStatus{URL: task.PRURL, State: "open", Draft: true, Own: true, HeadOID: "head-a", CheckedAt: time.Now()}
			if err := s.applyPRStatus(t.Context(), task, status); err != nil {
				t.Fatal(err)
			}
			g := superviseSignal{Todo: task.ID, Kind: sigDraftPR, PRURL: task.PRURL, Key: task.PRURL + "@head-a", At: time.Now().Add(-time.Hour)}
			s.supervise.mu.Lock()
			s.supervise.pending[g.id()] = g
			s.supervise.mu.Unlock()

			switch changed {
			case "new head":
				status.HeadOID = "head-b"
				if err := s.applyPRStatus(t.Context(), task, status); err != nil {
					t.Fatal(err)
				}
			case "ready":
				row := todoNow(s, task.ID)
				row.PRStatus.Draft = false
				s.todos.mu.Lock()
				s.todos.todos[task.ID].PRStatus = row.PRStatus
				s.todos.mu.Unlock()
			case "closed":
				row := todoNow(s, task.ID)
				row.PRStatus.State = "closed"
				s.todos.mu.Lock()
				s.todos.todos[task.ID].PRStatus = row.PRStatus
				s.todos.mu.Unlock()
			case "unlinked":
				s.setTaskStage(t.Context(), task.ID, "review", "https://github.com/example/app/pull/13")
			case "completed":
				now := time.Now()
				s.todos.mu.Lock()
				s.todos.todos[task.ID].DoneAt = &now
				s.todos.mu.Unlock()
			case "stale":
				row := todoNow(s, task.ID)
				row.PRStatus.CheckedAt = time.Now().Add(-triagePRStatusFreshFor - time.Second)
				s.todos.mu.Lock()
				s.todos.todos[task.ID].PRStatus = row.PRStatus
				s.todos.mu.Unlock()
			}

			if e, ok := s.digestEntry(t.Context(), g, ""); ok {
				t.Fatalf("legacy draft signal rendered after retirement: %+v", e)
			}
			sendPendingPRConflicts(t, s)
			if notices := hub.notices(); len(notices) != 0 {
				t.Fatalf("legacy draft signal was delivered: %q", notices)
			}
			if _, ok := pendingDraftPR(s, task.ID, task.PRURL); ok {
				t.Fatal("legacy draft signal stayed pending after the digest pass")
			}
		})
	}
}

func TestDraftPRFailedPersistenceDoesNotSignal(t *testing.T) {
	store := &memStore{}
	s, _, task := newPRConflictTask(t, store)
	store.FailPuts(errors.New("synthetic stage write failure"))
	err := s.applyPRStatus(t.Context(), task, stages.TodoPRStatus{URL: task.PRURL, State: "open", Draft: true, Own: true,
		HeadOID: "head-a", CheckedAt: time.Now()})
	if err == nil {
		t.Fatal("stage persistence unexpectedly succeeded")
	}
	if g, ok := pendingDraftPR(s, task.ID, task.PRURL); ok {
		t.Fatalf("uncommitted facts signalled: %+v", g)
	}
}
