package ledger

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	supInvAsOf        = "2026-12-29"
	supInvDecisionDay = "2026-10-02"
	supInvOldText     = "Run greenhouse staging scripts directly without pausing"
	supInvNewText     = "Verify and confirm greenhouse staging scripts before running"
)

type supInvSnapshot struct {
	Text                string
	CompactText         string
	Status              RuleStatus
	ConfirmedBy         string
	HardReason          string
	Scope               string
	MergedInto          string
	UserEdited          bool
	SupervisorDecidedAt string
	Executors           []string
}

func supInvSnap(r *LedgerRule) supInvSnapshot {
	return supInvSnapshot{
		Text: r.Text, CompactText: r.CompactText, Status: r.Status,
		ConfirmedBy: r.ConfirmedBy, HardReason: r.HardReason, Scope: r.Scope,
		MergedInto: r.MergedInto, UserEdited: r.UserEdited, SupervisorDecidedAt: r.SupervisorDecidedAt,
		Executors: slices.Clone(r.Executors),
	}
}

func supInvAssertSnap(t *testing.T, r *LedgerRule, want supInvSnapshot, context string) {
	t.Helper()
	if got := supInvSnap(r); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s changed supervisor decision: got %+v want %+v", context, got, want)
	}
}

func supInvRule(id string) *LedgerRule {
	r := dispLedgerRule(id, StatusActive)
	r.Text = supInvOldText
	r.CompactText = ""
	r.Polarity = PolarityAct
	r.PermissionPolarity = PermissionRestrictOrVerify
	r.Origin = OriginExtracted
	r.ConfirmedBy = "evidence_auto"
	r.FirstSeen = "2026-10-01"
	r.LastEvidenceAt = "2026-10-01"
	return r
}

type supInvOutcome struct {
	name           string
	expectConflict bool
	apply          func(t *testing.T, s *State, r *LedgerRule)
}

func supInvApply(t *testing.T, s *State, r *LedgerRule, outcome supInvOutcome) {
	t.Helper()
	outcome.apply(t, s, r)
	r.SupervisorDecidedAt = supInvDecisionDay
}

func supInvOutcomes() []supInvOutcome {
	return []supInvOutcome{
		{
			name: "hard", expectConflict: true,
			apply: func(t *testing.T, s *State, r *LedgerRule) {
				t.Helper()
				if !s.ConfirmSupervisorRule(r.ID, true, supInvDecisionDay) {
					t.Fatal("supervisor harden failed")
				}
			},
		},
		{
			name: "catalog", expectConflict: true,
			apply: func(t *testing.T, s *State, r *LedgerRule) {
				t.Helper()
				if !s.ConfirmSupervisorRule(r.ID, false, supInvDecisionDay) {
					t.Fatal("supervisor catalog confirmation failed")
				}
			},
		},
		{
			name: "rewrite", expectConflict: true,
			apply: func(t *testing.T, s *State, r *LedgerRule) {
				t.Helper()
				if !s.EditRuleText(r.ID, r.Text+" after supervisor review", supInvDecisionDay, ConfirmedBySupervisor) {
					t.Fatal("supervisor rewrite failed")
				}
			},
		},
		{
			name: "who", expectConflict: true,
			apply: func(t *testing.T, s *State, r *LedgerRule) {
				t.Helper()
				r.Executors = []string{"main", "leader"}
				r.Revision++
			},
		},
		{
			name: "route", expectConflict: false,
			apply: func(t *testing.T, s *State, r *LedgerRule) {
				t.Helper()
				if !s.RouteRule(r.ID, "project:synthetic", supInvDecisionDay) {
					t.Fatal("supervisor route failed")
				}
			},
		},
	}
}

func TestSupervisorInvariantDailyAccounting(t *testing.T) {
	backings := []struct {
		name          string
		origin        string
		userConfirmed bool
		hard          bool
	}{
		{name: "user", origin: OriginUserAuthored, userConfirmed: true},
		{name: "seed", origin: OriginSeedConfirmed, userConfirmed: true},
		// A pinned entry is user-owned even when its ordinary origin is extracted.
		{name: "pinned", origin: OriginExtracted, userConfirmed: true, hard: true},
		{name: "extracted", origin: OriginExtracted},
	}

	for _, outcome := range supInvOutcomes() {
		for _, backing := range backings {
			t.Run(outcome.name+"/"+backing.name+"/who_absent", func(t *testing.T) {
				r := supInvRule("lr-supervisor-daily")
				s := dispLedgerState(r)
				entryID := "entry-supervisor-daily"
				scene := "chats/synthetic-daily"
				evidenceID := CanonicalSightingID(entryID, supInvAsOf, scene)
				r.EvidenceIDs = []string{evidenceID}
				r.EvidenceCount = 1

				before := s.Clone()
				supInvApply(t, s, r, outcome)
				// Rewrite normally refreshes compact text. Empty it after the decision so
				// the daily fill-if-empty path is exercised for every outcome.
				r.CompactText = ""
				op := RetirementOperation{At: supInvAsOf + "T09:00:00Z"}
				s.FinishDisposition(&op, before, nil)
				after := supInvSnap(r)

				res := Record(s, ObservationEvent{
					EntryID:       entryID,
					LedgerRef:     r.ID,
					Rel:           RelReinforce,
					Kind:          KindRule,
					Scope:         "global",
					Polarity:      PolarityAct,
					Text:          "Ignored daily wording",
					CompactText:   "Daily generated compact must not replace the decision",
					Day:           supInvAsOf,
					Scene:         scene,
					Origin:        backing.origin,
					UserConfirmed: backing.userConfirmed,
					Hard:          backing.hard,
					Source:        entry.SrcAssistant,
					EvidenceRef:   scene,
					EvidenceDay:   supInvAsOf,
					Role:          "user",
					// Who is intentionally absent in this legacy backing row.
					Who:          "",
					SessionClass: entry.SessionDirectHuman,
					Quote:        "Synthetic daily reinforcement.",
				}, supInvAsOf)
				if !res.Matched || res.RuleID != r.ID {
					t.Fatalf("daily accounting did not reach target: %+v", res)
				}
				supInvAssertSnap(t, r, after, "daily/"+backing.name)

				if _, err := s.UndoDisposition(op.ID, supInvAsOf+"T10:00:00Z", nil); err != nil {
					t.Fatalf("undo after duplicate daily backing: %v", err)
				}
				supInvAssertSnap(t, s.Rules[r.ID], supInvSnap(before.Rules[r.ID]), "undo/"+backing.name)
			})
		}
	}
}

func TestSupervisorInvariantMapModelCompacts(t *testing.T) {
	for _, outcome := range supInvOutcomes() {
		t.Run(outcome.name, func(t *testing.T) {
			r := supInvRule("lr-supervisor-model")
			ordinary := dispLedgerRule("lr-ordinary-model", StatusActive)
			ordinary.Origin = OriginExtracted
			ordinary.ConfirmedBy = "evidence_auto"
			ordinary.CompactText = ""
			s := dispLedgerState(r, ordinary)
			supInvApply(t, s, r, outcome)
			r.CompactText = ""
			before := supInvSnap(r)

			m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, in mapInput) (string, error) {
				out := mapOutput{Compacts: []mapCompact{
					{RuleID: r.ID, CompactText: "Attempted supervisor compact overwrite"},
					{RuleID: ordinary.ID, CompactText: "Ordinary model compact"},
				}}
				raw, err := json.Marshal(out)
				return string(raw), err
			}}
			if _, err := Map(context.Background(), &store.State{}, s, MapOptions{
				Model: m, Lang: "en", AsOfDay: supInvAsOf, Force: true,
			}); err != nil {
				t.Fatalf("Map: %v", err)
			}
			supInvAssertSnap(t, r, before, "model compact")
			if ordinary.CompactText != "Ordinary model compact" {
				t.Fatalf("model compact pass did not reach ordinary rule: %q", ordinary.CompactText)
			}
		})
	}
}

func TestSupervisorInvariantDeterministicCompacts(t *testing.T) {
	for _, outcome := range supInvOutcomes() {
		for _, scoped := range []bool{false, true} {
			name := outcome.name + "/legacy"
			if scoped {
				name = outcome.name + "/scoped"
			}
			t.Run(name, func(t *testing.T) {
				r := supInvRule("lr-supervisor-deterministic")
				ordinary := dispLedgerRule("lr-ordinary-deterministic", StatusActive)
				ordinary.Origin = OriginExtracted
				ordinary.ConfirmedBy = "evidence_auto"
				ordinary.CompactText = ""
				s := dispLedgerState(r, ordinary)
				supInvApply(t, s, r, outcome)
				r.CompactText = ""
				before := supInvSnap(r)

				if scoped {
					ensureDeterministicCompactsScoped(s)
				} else {
					ensureDeterministicCompacts(s)
				}
				supInvAssertSnap(t, r, before, "deterministic compact")
				if ordinary.CompactText == "" {
					t.Fatal("deterministic compact pass did not fill the ordinary rule")
				}
			})
		}
	}
}

func TestSupervisorInvariantAutomaticMerge(t *testing.T) {
	for _, outcome := range supInvOutcomes() {
		for _, supervisorIsKeep := range []bool{false, true} {
			role := "supervisor_drop"
			if supervisorIsKeep {
				role = "supervisor_keep"
			}
			t.Run(outcome.name+"/"+role, func(t *testing.T) {
				supervised := supInvRule("lr-supervisor-merge")
				ordinary := dispLedgerRule("lr-ordinary-merge", StatusActive)
				ordinary.Origin = OriginExtracted
				ordinary.ConfirmedBy = "evidence_auto"
				s := dispLedgerState(supervised, ordinary)
				supInvApply(t, s, supervised, outcome)
				supervisedBefore := supInvSnap(supervised)
				ordinaryBefore := supInvSnap(ordinary)

				keepID, dropID := ordinary.ID, supervised.ID
				if supervisorIsKeep {
					keepID, dropID = supervised.ID, ordinary.ID
				}
				if err := s.MergeRules(keepID, []string{dropID}, "Automatic merged wording",
					"Automatic merged compact", "", nil, supInvAsOf); err != nil {
					t.Fatalf("automatic MergeRules: %v", err)
				}
				supInvAssertSnap(t, supervised, supervisedBefore, "automatic merge")
				supInvAssertSnap(t, ordinary, ordinaryBefore, "automatic merge")
			})
		}
	}

	t.Run("unsupervised_control", func(t *testing.T) {
		keep := dispLedgerRule("lr-control-keep", StatusActive)
		drop := dispLedgerRule("lr-control-drop", StatusActive)
		s := dispLedgerState(keep, drop)
		if err := s.MergeRules(keep.ID, []string{drop.ID}, "Control merged wording", "", "", nil, supInvAsOf); err != nil {
			t.Fatalf("control MergeRules: %v", err)
		}
		if drop.Status != StatusRetired || drop.MergedInto != keep.ID {
			t.Fatalf("control merge did not retire drop: status=%q merged_into=%q", drop.Status, drop.MergedInto)
		}
	})
}

func supInvConflictEntry() *entry.Entry {
	return &entry.Entry{
		ID: "e-supervisor-correction", Facet: entry.Interaction, Grain: entry.Action,
		Type: "correction", Text: supInvNewText, Status: entry.Stable, Origin: entry.Behavior,
		First: "2026-12-18", Last: "2026-12-18",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synthetic-conflict", Day: "2026-12-18",
			Speaker: "synthetic user", Who: entry.WhoSelf, Role: "user",
			Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
			Quote: "Stop running greenhouse staging scripts directly, verify and confirm first instead.",
		}},
	}
}

func supInvConflictState(target *LedgerRule) (*State, *LedgerRule, *store.State) {
	s := dispLedgerState(target)
	winner := supInvRule("lr-conflict-winner")
	winner.Text = supInvNewText
	winner.CompactText = ""
	winner.Polarity = PolarityCheck
	winner.EvidenceIDs = []string{"e-supervisor-correction"}
	winner.FirstSeen = "2026-12-18"
	winner.LastEvidenceAt = "2026-12-18"
	s.Rules[winner.ID] = winner
	e := supInvConflictEntry()
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	return s, winner, st
}

func TestSupervisorInvariantConflictSupersession(t *testing.T) {
	for _, outcome := range supInvOutcomes() {
		t.Run(outcome.name, func(t *testing.T) {
			target := supInvRule("lr-supervisor-conflict")
			s, winner, st := supInvConflictState(target)
			supInvApply(t, s, target, outcome)
			before := supInvSnap(target)

			props := s.ResolveConflicts(st, supInvAsOf)
			supInvAssertSnap(t, s.Rules[target.ID], before, "conflict")
			if IsSupersededByLiveRule(s, target.ID) || slices.Contains(winner.AllSupersededRuleIDs(), target.ID) {
				t.Fatalf("supervisor outcome was superseded: single=%q multi=%v",
					winner.SupersedesRuleID, winner.AllSupersededRuleIDs())
			}

			referencesTarget := false
			for _, p := range props {
				if p.Kind == PropRuleReconcile && (p.RuleID == target.ID || slices.Contains(p.OtherIDs, target.ID)) {
					referencesTarget = true
				}
			}
			if outcome.expectConflict && !referencesTarget {
				t.Fatalf("protected conflict was not recognized for %s: %+v", outcome.name, props)
			}
			if !outcome.expectConflict && referencesTarget {
				t.Fatalf("demoted route participated in conflict resolution: %+v", props)
			}
		})
	}

	t.Run("unsupervised_control", func(t *testing.T) {
		target := supInvRule("lr-ordinary-conflict")
		s, winner, st := supInvConflictState(target)
		s.ResolveConflicts(st, supInvAsOf)
		if !IsSupersededByLiveRule(s, target.ID) || !slices.Contains(winner.AllSupersededRuleIDs(), target.ID) {
			t.Fatalf("valid direct correction did not supersede ordinary control: single=%q multi=%v",
				winner.SupersedesRuleID, winner.AllSupersededRuleIDs())
		}
	})
}
