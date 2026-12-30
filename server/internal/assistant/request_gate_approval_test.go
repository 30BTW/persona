//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
)

func TestRequestGateKeepsApprovedEdgesAndChecksNewEdges(t *testing.T) {
	var s Service
	s.todos.todos = map[string]*Todo{
		"request":  {ID: "request", RequireAcceptedAfter: true},
		"piece":    {ID: "piece", PartOf: "request", After: []string{"new"}},
		"approved": {ID: "approved", PartOf: "request"},
		"new":      {ID: "new", PartOf: "request"},
	}
	task := PlanTask{TodoID: "piece", RequestGate: "request", After: []string{"approved"}}
	if got := s.requestBlockers(t.Context(), task); !slices.Equal(got, []string{"approved", "new"}) {
		t.Fatalf("after an edge edit, blockers = %v", got)
	}
}

func TestRequestGateOwnerReplyRound(t *testing.T) {
	closed := time.Now().UTC()
	asked, answered := closed.Add(-time.Minute), closed.Add(time.Minute)
	var s Service
	dep := &Todo{ID: "dep", PartOf: "root", DoneAt: &closed, DoneBy: db.DoneByReview,
		Supervision: &Supervision{State: todobook.ReviewAccepted, Reviews: []TaskReview{{Verdict: todobook.ReviewAccepted, UserCheck: true}}}}
	s.todos.todos = map[string]*Todo{"root": {ID: "root", RequireAcceptedAfter: true}, "piece": {ID: "piece", PartOf: "root", After: []string{"dep"}}, "dep": dep}
	task := PlanTask{TodoID: "piece", RequestGate: "root"}
	for _, tc := range []struct {
		name        string
		ask         acceptance.Ask
		reopen      *time.Time
		wantBlocked bool
	}{
		{"owner passes pending card after review", acceptance.Ask{AskedAt: asked, AcceptedAt: answered}, nil, false},
		{"assistant", acceptance.Ask{AskedAt: closed, AcceptedAt: answered, ByAssistant: true}, nil, true},
		{"owner passed before review", acceptance.Ask{AskedAt: asked, AcceptedAt: asked}, nil, true},
		{"card from before reopen", acceptance.Ask{AskedAt: asked, AcceptedAt: answered}, &closed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dep.ReopenedAt = tc.reopen
			s.accept = newAcceptance(&s)
			acceptancetest.PutAll(s.accept, map[string]*acceptance.Ask{"dep": &tc.ask})
			if got := s.requestBlockers(t.Context(), task); (len(got) > 0) != tc.wantBlocked {
				t.Fatalf("blockers = %v, want blocked %t", got, tc.wantBlocked)
			}
		})
	}
}
