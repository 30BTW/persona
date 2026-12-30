package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

type rawPendingEntry struct {
	Todo      string    `json:"Todo"`
	Kind      string    `json:"Kind"`
	Report    string    `json:"Report"`
	Key       string    `json:"Key"`
	Machine   string    `json:"Machine"`
	Session   string    `json:"Session"`
	Detail    string    `json:"Detail"`
	At        time.Time `json:"At"`
	NotBefore time.Time `json:"NotBefore"`
}

func (w *releaseScopeWorld) allPendingEntries() map[string]rawPendingEntry {
	w.t.Helper()
	var relay struct {
		SupervisePending map[string]rawPendingEntry `json:"supervise_pending"`
	}
	raw := w.st.rawSetting(relaySettingKey)
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, &relay); err != nil {
		w.t.Fatalf("unmarshal relay_queue: %v", err)
	}
	return relay.SupervisePending
}

func (w *releaseScopeWorld) pendingReportFor(session, kind string) (rawPendingEntry, string, bool) {
	w.t.Helper()
	for id, entry := range w.allPendingEntries() {
		if entry.Todo == stopTask && entry.Kind == "report" && entry.Report == kind && entry.Session == session {
			return entry, id, true
		}
	}
	return rawPendingEntry{}, "", false
}

// Reproduces the multi-agent same-kind report collision: when two agents on one task
// both submit held "blocked" reports, each must keep its own pending slot and NotBefore.
// Stopping the second reporter while the first keeps working must release only the second
// reporter's blocked report; stopping the first reporter while the second keeps working
// must release only the first reporter's blocked report.
func TestConcurrentSameKindBlockedReportsKeepIndependentSlotsAndReleases(t *testing.T) {
	t.Run("later_reporter_stops_while_earlier_keeps_working", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
			defer restore()

			w := newReleaseScopeWorld(t, true)
			svc, stop := w.startManager()

			const wordsA = "agent A blocked on staging DB credentials"
			const wordsB = "agent B blocked on CI runner quota"
			w.reportMidTurn(svc, "server", stopAgent, "blocked", wordsA)
			w.advance(5 * time.Second)
			w.reportMidTurn(svc, "server", scopeOther, "blocked", wordsB)

			entryA, idA, okA := w.pendingReportFor(stopAgent, "blocked")
			entryB, idB, okB := w.pendingReportFor(scopeOther, "blocked")
			if !okA || !okB || idA == idB {
				t.Fatalf("expected two distinct pending blocked slots, got okA=%v idA=%q okB=%v idB=%q all=%+v",
					okA, idA, okB, idB, w.allPendingEntries())
			}
			if entryA.NotBefore.IsZero() || entryB.NotBefore.IsZero() || entryA.NotBefore.Equal(entryB.NotBefore) {
				t.Fatalf("expected independent non-zero NotBefore per agent, got A=%v B=%v", entryA.NotBefore, entryB.NotBefore)
			}

			// Agent B (the later reporter) stops while Agent A continues working.
			stop()
			workB := time.Now().UTC().Add(-10 * time.Second)
			endedB := time.Now().UTC().Add(time.Second)
			w.setAgentState("server", stopAgent, proto.StatusWorking, proto.StateWorking, "", 4)
			w.setAgentState("server", scopeOther, proto.StatusIdle, proto.StateIdle, "agent B interrupted on quota", 5)
			w.seedReplaySignal("server", scopeOther, "turn-b-cut", workB, endedB, map[string]any{
				"kind":    "interrupted",
				"key":     "interrupted-b",
				"machine": "server",
				"session": scopeOther,
				"detail":  "agent B interrupted on quota",
			})
			svc, stop = w.startManager()

			w.advance(stopPass)
			w.pushSessions(svc, "server")

			if gotB := w.told(wordsB); gotB != 1 {
				t.Fatalf("agent B blocked report was not released on agent B stop (got %d): sends=%q", gotB, w.sentSince(0))
			}
			if gotA := w.told(wordsA); gotA != 0 {
				t.Fatalf("agent B stop prematurely released agent A blocked report: sends=%q", w.sentSince(0))
			}
			afterA, _, stillHeldA := w.pendingReportFor(stopAgent, "blocked")
			if !stillHeldA || afterA.NotBefore.IsZero() {
				t.Fatalf("agent A blocked report lost its hold: stillHeld=%v entry=%+v", stillHeldA, afterA)
			}

			// Timeout fallback delivers Agent A's still-held report once its own hold expires.
			stop()
			w.advance(2*time.Minute + stopPass)
			svc, stop = w.startManager()
			defer stop()
			w.advance(stopPass)
			if gotA := w.told(wordsA); gotA != 1 {
				t.Fatalf("agent A blocked report did not deliver after hold timeout (got %d): sends=%q", gotA, w.sentSince(0))
			}
		})
	})

	t.Run("earlier_reporter_stops_releases_only_earlier_reporter", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
			defer restore()

			w := newReleaseScopeWorld(t, true)
			svc, stop := w.startManager()

			const wordsA = "agent A blocked waiting on API schema"
			const wordsB = "agent B blocked waiting on build cache"
			w.reportMidTurn(svc, "server", stopAgent, "blocked", wordsA)
			w.advance(5 * time.Second)
			w.reportMidTurn(svc, "server", scopeOther, "blocked", wordsB)

			// Agent A (the earlier reporter) stops while Agent B continues working.
			stop()
			workA := time.Now().UTC().Add(-10 * time.Second)
			endedA := time.Now().UTC().Add(time.Second)
			w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, "agent A stopped on schema", 5)
			w.setAgentState("server", scopeOther, proto.StatusWorking, proto.StateWorking, "", 4)
			w.seedReplaySignal("server", stopAgent, "turn-a-cut", workA, endedA, map[string]any{
				"kind":    "interrupted",
				"key":     "interrupted-a",
				"machine": "server",
				"session": stopAgent,
				"detail":  "agent A stopped on schema",
			})
			svc, stop = w.startManager()

			w.advance(stopPass)
			w.pushSessions(svc, "server")

			if gotA := w.told(wordsA); gotA != 1 {
				t.Fatalf("agent A stop failed to release agent A's own blocked report (got %d): sends=%q", gotA, w.sentSince(0))
			}
			if gotB := w.told(wordsB); gotB != 0 {
				t.Fatalf("agent A stop prematurely released agent B blocked report: sends=%q", w.sentSince(0))
			}
			afterB, _, stillHeldB := w.pendingReportFor(scopeOther, "blocked")
			if !stillHeldB || afterB.NotBefore.IsZero() {
				t.Fatalf("agent B blocked report lost its hold: stillHeld=%v entry=%+v", stillHeldB, afterB)
			}

			// Next, Agent B stops (judged idle) well before timeout -> Agent B's blocked report releases now.
			stop()
			workB := time.Now().UTC().Add(-2 * time.Second)
			endedB := time.Now().UTC().Add(time.Second)
			w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, "", 6)
			w.setAgentState("server", scopeOther, proto.StatusIdle, proto.StateIdle, "", 6)
			w.seedOwedJudgment("server", scopeOther, "turn-b", workB, endedB, map[string]any{
				"verdict": "not_done",
				"reason":  "agent B stopped waiting on build cache",
			})
			svc, stop = w.startManager()
			defer stop()
			w.advance(stopPass)
			w.pushSessions(svc, "server")

			if gotB := w.told(wordsB); gotB != 1 {
				t.Fatalf("agent B stop did not release agent B's blocked report (got %d): sends=%q", gotB, w.sentSince(0))
			}
		})
	})
}

// Verifies two agents on the same task emitting the same stop kind keep separate pending slots
// and both reach the supervisor without overwriting each other.
func TestConcurrentSameKindStopsCoexistPerAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()

		w := newReleaseScopeWorld(t, true)
		now := time.Now().UTC()
		const reasonA = "agent A hit model gateway timeout"
		const reasonB = "agent B hit model rate limit"
		w.st.seedSetting(relaySettingKey, map[string]any{
			"supervise_pending": map[string]any{
				stopTask + "|interrupted@agent:server/" + stopAgent: map[string]any{
					"Todo":    stopTask,
					"Kind":    "interrupted",
					"Key":     now.Add(-2 * time.Second).Format(time.RFC3339Nano),
					"At":      now.Add(-2 * time.Second),
					"Machine": "server",
					"Session": stopAgent,
					"Detail":  reasonA,
				},
				stopTask + "|interrupted@agent:server/" + scopeOther: map[string]any{
					"Todo":    stopTask,
					"Kind":    "interrupted",
					"Key":     now.Add(-time.Second).Format(time.RFC3339Nano),
					"At":      now.Add(-time.Second),
					"Machine": "server",
					"Session": scopeOther,
					"Detail":  reasonB,
				},
			},
		})

		svc, stop := w.startManager()
		defer stop()
		w.advance(stopPass)
		w.pushSessions(svc, "server")

		if gotA, gotB := w.told(reasonA), w.told(reasonB); gotA != 1 || gotB != 1 {
			t.Fatalf("expected both per-agent stops to deliver once, got A=%d B=%d; sends=%q", gotA, gotB, w.sentSince(0))
		}
		if rem := w.allPendingEntries(); len(rem) != 0 {
			t.Fatalf("expected all pending stops to be acknowledged, remaining=%+v", rem)
		}
	})
}

// Verifies legacy task-level pending keys persisted before upgrade survive restart, migrate cleanly
// (including machine alias normalization), coexist with new per-agent reports, and acknowledge cleanly.
func TestLegacyTaskLevelPendingKeysRecoverAndAckOnRestart(t *testing.T) {
	t.Run("attributed_alias_and_unattributed_legacy_reports_recover_and_ack", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
			defer restore()

			w := newReleaseScopeWorld(t, true)
			now := time.Now().UTC()
			const legacyAttrWords = "legacy attributed blocked report from alias machine"
			const legacyUnattrWords = "legacy unattributed task question"
			const peerWords = "new peer B blocked report after upgrade"

			w.st.seedSetting(relaySettingKey, map[string]any{
				"supervise_pending": map[string]any{
					stopTask + "|report:blocked": map[string]any{
						"Todo":      stopTask,
						"Kind":      "report",
						"Report":    "blocked",
						"Key":       now.Add(-20 * time.Second).Format(time.RFC3339Nano),
						"At":        now.Add(-20 * time.Second),
						"Machine":   "box-alias",
						"Session":   stopAgent,
						"Detail":    legacyAttrWords,
						"NotBefore": now.Add(time.Minute),
					},
					stopTask + "|report:question": map[string]any{
						"Todo":   stopTask,
						"Kind":   "report",
						"Report": "question",
						"Key":    now.Add(-15 * time.Second).Format(time.RFC3339Nano),
						"At":     now.Add(-15 * time.Second),
						"Detail": legacyUnattrWords,
					},
				},
			})

			svc, stop := w.startManager()
			w.advance(stopPass)
			w.pushSessions(svc, "server")

			// Unattributed legacy question had no hold and must deliver and be acknowledged immediately.
			if got := w.told(legacyUnattrWords); got != 1 {
				t.Fatalf("legacy unattributed question told %d times, want 1; sends=%q", got, w.sentSince(0))
			}

			// Attributed legacy blocked report must have migrated off the legacy task-level slot
			// to its canonical per-agent slot while staying held.
			pending := w.allPendingEntries()
			if _, legacyStillPresent := pending[stopTask+"|report:blocked"]; legacyStillPresent {
				t.Fatalf("legacy task-level key was not migrated on restart: %+v", pending)
			}
			migrated, migratedID, ok := w.pendingReportFor(stopAgent, "blocked")
			if !ok || migrated.Machine != "server" || !strings.Contains(migratedID, "@agent:server/"+stopAgent) {
				t.Fatalf("legacy attributed report not migrated to canonical per-agent slot: ok=%v id=%q entry=%+v", ok, migratedID, migrated)
			}

			// Peer B emits a fresh blocked report; it must not collide with the migrated legacy report.
			w.reportMidTurn(svc, "server", scopeOther, "blocked", peerWords)
			if _, idB, okB := w.pendingReportFor(scopeOther, "blocked"); !okB || idB == migratedID {
				t.Fatalf("peer B report collided with migrated legacy slot: okB=%v idB=%q migratedID=%q", okB, idB, migratedID)
			}

			// Stopping agent A releases only agent A's migrated legacy report and clears its outbox entry.
			stop()
			workA := time.Now().UTC().Add(-10 * time.Second)
			endedA := time.Now().UTC().Add(time.Second)
			w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, "", 6)
			w.setAgentState("server", scopeOther, proto.StatusIdle, proto.StateIdle, "", 6)
			w.seedOwedJudgment("server", stopAgent, "turn-a", workA, endedA, map[string]any{
				"verdict": "not_done",
				"reason":  "agent A stopped after restart",
			})
			svc, stop = w.startManager()
			defer stop()
			w.advance(stopPass)
			w.pushSessions(svc, "server")

			if got := w.told(legacyAttrWords); got != 1 {
				t.Fatalf("migrated legacy report did not release on agent A stop (got %d): sends=%q", got, w.sentSince(0))
			}
			if got := w.told(peerWords); got != 0 {
				t.Fatalf("agent A stop prematurely released peer B report: sends=%q", w.sentSince(0))
			}
			if _, _, stillA := w.pendingReportFor(stopAgent, "blocked"); stillA {
				t.Fatalf("delivered legacy report remained in durable outbox: %+v", w.allPendingEntries())
			}
		})
	})

	t.Run("legacy_pending_already_in_queue_acked_on_restart_without_duplicate", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
			defer restore()

			w := newReleaseScopeWorld(t, true)
			now := time.Now().UTC()
			key := now.Add(-10 * time.Second).Format(time.RFC3339Nano)
			const words = "already queued before crash"
			sig := map[string]any{
				"Todo":    stopTask,
				"Kind":    "report",
				"Report":  "blocked",
				"Key":     key,
				"At":      now.Add(-10 * time.Second),
				"Machine": "box-alias",
				"Session": stopAgent,
				"Detail":  words,
			}
			sigJSON, _ := json.Marshal([]any{sig})
			w.st.seedSetting(relaySettingKey, map[string]any{
				"supervise_pending": map[string]any{
					stopTask + "|report:blocked": sig,
				},
				"queue": map[string][]map[string]any{
					rewoundChat: {{
						"From":    "supervise",
						"Tool":    "supervise",
						"At":      now.Add(-5 * time.Second),
						"Text":    words,
						"Signals": string(sigJSON),
						"Urgent":  true,
					}},
				},
			})

			svc, stop := w.startManager()
			defer stop()
			w.advance(stopPass)
			w.pushSessions(svc, "server")

			if rem := w.allPendingEntries(); len(rem) != 0 {
				t.Fatalf("legacy pending key already present in queue was not ACKed on restart: %+v", rem)
			}
			if got := w.told(words); got != 1 {
				t.Fatalf("expected queued legacy report to be delivered exactly once, got %d; sends=%q", got, w.sentSince(0))
			}
		})
	})
}

// Verifies pre-upgrade report pending keys carrying an @after:<gen> generation suffix
// migrate cleanly on restart, leave zero zombie entries after delivery/Ack (no duplicate
// delivery past the dedup window), and retract cleanly when the agent resumes work.
func TestLegacyGenerationReportKeyMigratesDeliversAcksAndRetractsCleanly(t *testing.T) {
	t.Run("migrate_deliver_ack_no_zombie_no_duplicate", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
			defer restore()

			w := newReleaseScopeWorld(t, true)
			now := time.Now().UTC()
			const genWords = "legacy generation blocked report after prior batch"
			const roWords = "legacy readonly stop generation report"
			w.st.seedSetting(relaySettingKey, map[string]any{
				"supervise_pending": map[string]any{
					stopTask + "|report:blocked@after:gen42": map[string]any{
						"Todo":           stopTask,
						"Kind":           "report",
						"Report":         "blocked",
						"Key":            now.Add(-20 * time.Second).Format(time.RFC3339Nano),
						"At":             now.Add(-20 * time.Second),
						"generation_key": "gen42",
						"Machine":        "box-alias",
						"Session":        stopAgent,
						"Detail":         genWords,
					},
					stopTask + "|report:blocked@readonly-stop@after:gen7": map[string]any{
						"Todo":           stopTask,
						"Kind":           "report",
						"Report":         "blocked",
						"Key":            "readonly-stop:edit",
						"At":             now.Add(-15 * time.Second),
						"generation_key": "gen7",
						"Machine":        "server",
						"Session":        scopeOther,
						"Detail":         roWords,
					},
				},
			})

			svc, stop := w.startManager()
			w.advance(stopPass)
			w.pushSessions(svc, "server")

			if got := w.told(genWords); got != 1 {
				t.Fatalf("legacy @after:<gen> blocked report told %d times, want 1; sends=%q", got, w.sentSince(0))
			}
			if got := w.told(roWords); got != 1 {
				t.Fatalf("legacy readonly-stop @after:<gen> report told %d times, want 1; sends=%q", got, w.sentSince(0))
			}
			if rem := w.allPendingEntries(); len(rem) != 0 {
				t.Fatalf("legacy @after:<gen> report left zombie pending entries after Ack: %+v", rem)
			}

			// Advance past the 24h dedup window and restart: zero duplicate notifications must fire.
			stop()
			w.advance(25 * time.Hour)
			svc, stop = w.startManager()
			defer stop()
			w.advance(stopPass)
			w.pushSessions(svc, "server")

			if got := w.told(genWords); got != 1 {
				t.Fatalf("legacy @after:<gen> report re-delivered after restart (got %d): sends=%q", got, w.sentSince(0))
			}
			if got := w.told(roWords); got != 1 {
				t.Fatalf("legacy readonly-stop @after:<gen> report re-delivered after restart (got %d): sends=%q", got, w.sentSince(0))
			}
		})
	})

	t.Run("held_legacy_generation_report_migrates_and_retracts_cleanly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
			defer restore()

			w := newReleaseScopeWorld(t, true)
			now := time.Now().UTC()
			const heldWords = "held legacy generation blocked report to retract"
			w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, "", 4)
			w.st.seedSetting(relaySettingKey, map[string]any{
				"supervise_pending": map[string]any{
					stopTask + "|report:blocked@after:gen99": map[string]any{
						"Todo":           stopTask,
						"Kind":           "report",
						"Report":         "blocked",
						"Key":            now.Add(-20 * time.Second).Format(time.RFC3339Nano),
						"At":             now.Add(-20 * time.Second),
						"generation_key": "gen99",
						"Machine":        "box-alias",
						"Session":        stopAgent,
						"Detail":         heldWords,
						"NotBefore":      now.Add(2 * time.Minute),
					},
				},
			})

			svc, stop := w.startManager()
			w.advance(stopPass)
			w.pushSessions(svc, "server")

			pending := w.allPendingEntries()
			if _, hasOld := pending[stopTask+"|report:blocked@after:gen99"]; hasOld {
				t.Fatalf("legacy @after:<gen> key was not migrated on restart: %+v", pending)
			}
			wantNewKey := stopTask + "|report:blocked@agent:server/" + stopAgent + "@after:gen99"
			if got, ok := pending[wantNewKey]; !ok || got.Machine != "server" {
				t.Fatalf("expected migrated slot %q on canonical server, got pending=%+v", wantNewKey, pending)
			}

			// Agent resumes working -> retraction must clear the migrated @after:<gen> slot with zero residue.
			w.setAgentState("server", stopAgent, proto.StatusWorking, proto.StateWorking, "", 5)
			svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: stopAgent})
			w.advance(stopPass)

			if rem := w.allPendingEntries(); len(rem) != 0 {
				t.Fatalf("retraction left residue for migrated @after:<gen> report: %+v", rem)
			}

			// Stop manager before advancing past original NotBefore, then restart: retracted report must stay gone.
			stop()
			w.advance(3 * time.Minute)
			svc, stop = w.startManager()
			defer stop()
			w.advance(stopPass)
			if got := w.told(heldWords); got != 0 {
				t.Fatalf("retracted legacy @after:<gen> report was delivered after hold expiry (got %d): sends=%q", got, w.sentSince(0))
			}
		})
	})
}

// Verifies embedded-machine pending keys (foreground_stalled, leader_down) rekey to their
// canonical machine slot on restart, preserve earliest At and newest Detail on conflict merge,
// and clear with zero residue after delivery and Ack.
func TestEmbeddedMachineAliasPendingKeysRekeyAndAckOnRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()

		w := newReleaseScopeWorld(t, true)
		now := time.Now().UTC()
		earlyAt := now.Add(-40 * time.Second)
		laterAt := now.Add(-10 * time.Second)
		const newerStall = "pane stalled waiting on prompt (newer snapshot)"
		const leaderWords = "direction leader launcher hit quota limit"

		w.st.seedSetting(relaySettingKey, map[string]any{
			"supervise_pending": map[string]any{
				stopTask + "|foreground_stalled@box-alias/" + stopAgent: map[string]any{
					"Todo":      stopTask,
					"Kind":      "foreground_stalled",
					"Key":       "stall-old",
					"At":        earlyAt,
					"Machine":   "box-alias",
					"Session":   stopAgent,
					"Detail":    "pane stalled waiting on prompt (older snapshot)",
					"NotBefore": now.Add(time.Minute),
					"Minutes":   15,
				},
				stopTask + "|foreground_stalled@server/" + stopAgent: map[string]any{
					"Todo":      stopTask,
					"Kind":      "foreground_stalled",
					"Key":       "stall-new",
					"At":        laterAt,
					"Machine":   "server",
					"Session":   stopAgent,
					"Detail":    newerStall,
					"NotBefore": now.Add(time.Minute),
					"Minutes":   18,
				},
				"leader_down@box-alias/lead-conv-1": map[string]any{
					"Kind":      "leader_down",
					"Report":    "down",
					"Key":       "leader-down-1",
					"At":        now.Add(-20 * time.Second),
					"Machine":   "box-alias",
					"Session":   "lead-conv-1",
					"Detail":    leaderWords,
					"NotBefore": now.Add(time.Minute),
				},
			},
		})

		svc, stop := w.startManager()
		w.advance(stopPass)

		pending := w.allPendingEntries()
		if _, hasOldFS := pending[stopTask+"|foreground_stalled@box-alias/"+stopAgent]; hasOldFS {
			t.Fatalf("foreground_stalled alias key was not rekeyed on restart: %+v", pending)
		}
		if _, hasOldLD := pending["leader_down@box-alias/lead-conv-1"]; hasOldLD {
			t.Fatalf("leader_down alias key was not rekeyed on restart: %+v", pending)
		}
		fsKey := stopTask + "|foreground_stalled@server/" + stopAgent
		fsEntry, okFS := pending[fsKey]
		if !okFS || fsEntry.Machine != "server" || fsEntry.Detail != newerStall || !fsEntry.At.Equal(earlyAt) {
			t.Fatalf("rekeyed foreground_stalled mismatch: ok=%v entry=%+v wantAt=%v", okFS, fsEntry, earlyAt)
		}
		ldKey := "leader_down@server/lead-conv-1"
		ldEntry, okLD := pending[ldKey]
		if !okLD || ldEntry.Machine != "server" || ldEntry.Detail != leaderWords {
			t.Fatalf("rekeyed leader_down mismatch: ok=%v entry=%+v", okLD, ldEntry)
		}

		// Stop before advancing past NotBefore, then restart so both rekeyed signals deliver and Ack with zero residue.
		stop()
		w.advance(time.Minute + stopPass)
		svc, stop = w.startManager()
		defer stop()
		w.advance(stopPass)
		w.pushSessions(svc, "server")
		if rem := w.allPendingEntries(); len(rem) != 0 {
			t.Fatalf("rekeyed foreground_stalled/leader_down left pending residue after delivery: %+v", rem)
		}
		if got := w.told("signal=leader_down"); got != 1 {
			t.Fatalf("rekeyed leader_down told %d times, want 1; sends=%q", got, w.sentSince(0))
		}
	})
}
