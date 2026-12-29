package collab_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabwire"
)

type chairDecisionStore struct {
	collab.Store
	writes []string
	fail   string
	err    error
}

func (s *chairDecisionStore) PutRun(ctx context.Context, run collabwire.GroupRun) error {
	s.writes = append(s.writes, "run")
	if s.fail == "run" {
		return s.err
	}
	return s.Store.PutRun(ctx, run)
}

func (s *chairDecisionStore) PutGroup(ctx context.Context, g collabwire.Group) error {
	s.writes = append(s.writes, "group")
	if s.fail == "group" {
		return s.err
	}
	return s.Store.PutGroup(ctx, g)
}

func TestChairDecisionSaves(t *testing.T) {
	for _, tc := range []struct {
		name            string
		converged, wait bool
		maxRounds       int
		status          collabwire.GroupRunStatus
		reason          collabwire.RunStopReason
		phase           collabwire.RoundtablePhase
	}{
		{"converged", true, false, 3, collabwire.GroupRunStatusConverged, collabwire.RunStopReasonConverged, collabwire.RoundtablePhaseClosed},
		{"waiting", true, true, 3, collabwire.GroupRunStatusWaitingDecision, collabwire.RunStopReasonWaitingOwnerDecision, collabwire.RoundtablePhaseWaitingDecision},
		{"forced", false, false, 1, collabwire.GroupRunStatusStopped, collabwire.RunStopReasonMaxRoundsReached, collabwire.RoundtablePhaseClosed},
		{"advance", false, false, 3, collabwire.GroupRunStatusRunning, "", collabwire.RoundtablePhaseStatements},
	} {
		for _, fail := range []string{"run", "group", "success", "no summary"} {
			t.Run(tc.name+"/"+fail, func(t *testing.T) {
				ctx := t.Context()
				clock := newFakeClock()
				store := &chairDecisionStore{Store: collab.NewMemoryStore(), err: errors.New("decision write failed")}
				eng, g, events := setupStandardGroup(t, store, clock, collabwire.RunPolicy{
					Mode: collabwire.RunPolicyModeRoundtable, ChairID: "p_owner", MaxRounds: tc.maxRounds, MaxNoEvidenceRounds: 3,
				})
				run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
					GroupID: g.ID, Topic: "Choose a design", AutoConfirm: true,
					Policy: collabwire.RunPolicy{ChairID: "p_owner", ParticipantOrder: []collabwire.ParticipantID{"p_coder"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: *run.ActiveTurn, Text: "Option one"}); err != nil {
					t.Fatal(err)
				}
				store.fail, store.writes = fail, nil
				*events = nil
				clock.Advance(time.Second)
				now := clock.Now()
				req := collabwire.ChairDecisionRequest{GroupID: g.ID, RunID: run.ID, ChairID: "p_owner", Converged: tc.converged, RequiresOwnerDecision: tc.wait, Summary: "One option"}
				if fail == "no summary" {
					req.Summary = ""
				}
				got, err := eng.ChairEvaluate(ctx, req)
				writes := []string{"run", "group"}
				if fail == "run" {
					writes = writes[:1]
				}
				if !slices.Equal(store.writes, writes) {
					t.Fatalf("writes = %v, want %v", store.writes, writes)
				}
				if fail == "run" || fail == "group" {
					if err != store.err || got.ID != "" || len(*events) != 0 {
						t.Fatalf("failed save returned %v, %v and emitted %v", got.ID, err, *events)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got.Status != tc.status || got.StopReason != tc.reason || got.RoundtablePhase != tc.phase || !got.UpdatedAt.Equal(now) {
					t.Fatalf("decision = %+v", got)
				}
				saved, ok, err := store.GetRun(ctx, run.ID)
				if err != nil || !ok || saved.Status != tc.status || saved.StopReason != tc.reason || saved.RoundtablePhase != tc.phase ||
					!saved.UpdatedAt.Equal(now) || saved.CurrentRound != got.CurrentRound || !reflect.DeepEqual(saved.ActiveTurn, got.ActiveTurn) {
					t.Fatalf("saved run = %+v, %v", saved, err)
				}
				group, ok, err := store.GetGroup(ctx, g.ID)
				if err != nil || !ok || !group.UpdatedAt.Equal(now) || (group.ActiveRunID == run.ID) != (tc.wait || tc.reason == "") {
					t.Fatalf("saved group = %+v, %v", group, err)
				}
				event := func(kind collabwire.CollabEventKind, detail string) collabwire.CollabEvent {
					return collabwire.CollabEvent{Kind: kind, GroupID: g.ID, RunID: run.ID, Epoch: run.Epoch, At: now, Detail: detail}
				}
				phase := func(p collabwire.RoundtablePhase) collabwire.CollabEvent {
					return event(collabwire.CollabEventKindPhaseChanged, string(p))
				}
				want := []collabwire.CollabEvent{phase(collabwire.RoundtablePhaseChairEval)}
				if req.Summary != "" {
					msgs, _, _, err := store.ListMessages(ctx, g.ID, 0, 0, 10)
					if err != nil {
						t.Fatal(err)
					}
					i := slices.IndexFunc(msgs, func(m collabwire.GroupMessage) bool { return m.Kind == collabwire.GroupMessageKindChairSummary })
					if i < 0 {
						t.Fatal("missing chair summary")
					}
					appended := event(collabwire.CollabEventKindMessageAppended, "")
					appended.MessageID = msgs[i].ID
					want = append(want, appended)
				}
				if tc.reason != "" {
					want = append(want, phase(collabwire.RoundtablePhaseSynthesize), event(collabwire.CollabEventKindRunStopped, string(tc.reason)))
				} else {
					if got.CurrentRound != 2 || got.ActiveTurn == nil {
						t.Fatalf("next round = %+v", got)
					}
					issued := event(collabwire.CollabEventKindTurnIssued, "issued round 2 turn to p_coder")
					issued.TurnID = got.ActiveTurn.TurnID
					want = append(want, phase(collabwire.RoundtablePhaseNextRound), phase(collabwire.RoundtablePhaseStatements), issued)
				}
				if !slices.Equal(*events, want) {
					t.Fatalf("events = %+v, want %+v", *events, want)
				}
			})
		}
	}
}
