package integration_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	followDefaultModel  = "claude-opus"
	followDefaultEffort = "high"
	followNewModel      = "claude-sonnet"
	followNewEffort     = "medium"
)

// followSegment is the active segment's long-lived execution settings plus the
// pick bookkeeping the switch fence compares.
type followSegment struct {
	launcher, model, effort, permission string
	id, machine, session, engine        string
	runtime, channel                    string
	epoch                               int64
	version                             db.PickVersion
}

func loadFollowSegment(t *testing.T, r *relayRig) followSegment {
	t.Helper()
	ctx := t.Context()
	conv, err := r.st.LogicalConversation(ctx, "server", "chat")
	if err != nil {
		t.Fatalf("load logical conversation: %v", err)
	}
	if conv == nil {
		t.Fatalf("logical conversation chat missing")
	}
	a, ok := conv.Active()
	if !ok {
		t.Fatalf("chat has no active segment")
	}
	route := conv.Route(a.ID)
	version, err := r.st.ConversationPickVersion(ctx, "server", "chat")
	if err != nil {
		t.Fatalf("load pick version: %v", err)
	}
	return followSegment{
		launcher: a.Launcher, model: a.Model, effort: a.Effort, permission: a.PermissionMode,
		id: a.ID, machine: a.MachineID, session: a.SessionID, engine: a.Engine,
		runtime: route.Runtime, channel: route.Channel, epoch: conv.Epoch, version: version,
	}
}

func assertFollowSegmentUnchanged(t *testing.T, before, after followSegment) {
	t.Helper()
	if after != before {
		t.Fatalf("conversation settings changed:\nbefore=%+v\nafter =%+v", before, after)
	}
}

// setupFollowRig initializes the second segment to the requested pick and binds
// the assistant default to claude-opus/high.
func setupFollowRig(t *testing.T, segModel, segEffort string) *relayRig {
	t.Helper()
	ctx := t.Context()
	r := newRelayRig(t, "claude", "claude", nil, "")
	r.hub.engines["codex"] = "codex"
	must(t, r.st.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{
		Revision: 2,
		Binding: assistantwire.ModelBinding{
			Provider: "launcher.claude", Model: followDefaultModel, Effort: followDefaultEffort,
		},
	}))
	r.ProfileChanged(ctx)
	must(t, r.st.SetConversationPick(ctx, "server", "chat", 2, db.ConversationPick{
		Launcher: "claude", Model: segModel, Effort: segEffort,
	}))
	return r
}

func setFollowDefault(t *testing.T, r *relayRig, revision int64, model, effort string) {
	t.Helper()
	ctx := t.Context()
	must(t, r.st.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{
		Revision: revision,
		Binding: assistantwire.ModelBinding{
			Provider: "launcher.claude", Model: model, Effort: effort,
		},
	}))
	r.ProfileChanged(ctx)
}

// pollUntil checks ok on a ticker until it reports true or timeout elapses.
func pollUntil(t *testing.T, timeout time.Duration, ok func() bool) bool {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if ok() {
			return true
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			return false
		}
	}
}

// waitForOwnerLedger waits until the owner turn row for clientMsgID is durable.
// The row is written only after turn recording has run, so waiting on it avoids
// observing the conversation before capture/record finishes.
func waitForOwnerLedger(t *testing.T, r *relayRig, clientMsgID string) {
	t.Helper()
	waitForOwnerLedgerSession(t, r, "chat", clientMsgID)
}

func waitForOwnerLedgerSession(t *testing.T, r *relayRig, session, clientMsgID string) {
	t.Helper()
	ready := pollUntil(t, 20*time.Second, func() bool {
		exists, err := r.st.TurnExecutionExists(t.Context(), "server", session, clientMsgID)
		if err != nil {
			t.Fatalf("check owner ledger: %v", err)
		}
		return exists
	})
	if !ready {
		t.Fatalf("owner ledger row for %q never appeared", clientMsgID)
	}
}

// waitForSystemLedger waits for a manager/system turn row on chat, used by relays.
func waitForSystemLedger(t *testing.T, r *relayRig) db.TurnExecution {
	t.Helper()
	var row db.TurnExecution
	ready := pollUntil(t, 20*time.Second, func() bool {
		rows, err := r.st.RecoverableTurns(t.Context(), "server", "chat", 100)
		if err != nil {
			t.Fatalf("list ledger rows: %v", err)
		}
		for _, candidate := range rows {
			if strings.HasPrefix(candidate.ClientMsgID, "sys-turn:") {
				row = candidate
				return true
			}
		}
		return false
	})
	if !ready {
		t.Fatalf("system ledger row for chat never appeared")
	}
	return row
}

// waitForNewSystemLedger waits for a system turn row whose id differs from
// the previously observed one, so a second relay cannot match the first row.
func waitForNewSystemLedger(t *testing.T, r *relayRig, after string) db.TurnExecution {
	t.Helper()
	var row db.TurnExecution
	ready := pollUntil(t, 20*time.Second, func() bool {
		rows, err := r.st.RecoverableTurns(t.Context(), "server", "chat", 100)
		if err != nil {
			t.Fatalf("list ledger rows: %v", err)
		}
		for _, candidate := range rows {
			if strings.HasPrefix(candidate.ClientMsgID, "sys-turn:") && candidate.ClientMsgID != after {
				row = candidate
				return true
			}
		}
		return false
	})
	if !ready {
		t.Fatalf("new system ledger row after %q never appeared", after)
	}
	return row
}

func waitForSent(t *testing.T, r *relayRig, text string) sentRelay {
	t.Helper()
	var found sentRelay
	ready := pollUntil(t, 20*time.Second, func() bool {
		sent, _ := r.hub.sentTo("active")
		for _, s := range sent {
			if strings.Contains(s.Text, text) {
				found = s
				return true
			}
		}
		return false
	})
	if !ready {
		sent, _ := r.hub.sentTo("active")
		t.Fatalf("message %q was not delivered to active: %+v", text, sent)
	}
	return found
}

func countSent(t *testing.T, r *relayRig, text string) int {
	t.Helper()
	sent, _ := r.hub.sentTo("active")
	n := 0
	for _, s := range sent {
		if strings.Contains(s.Text, text) {
			n++
		}
	}
	return n
}

// observeSwitch polls the batch status, whose refresh runs the switch advance,
// until until reports true or the timeout elapses.
func observeSwitch(t *testing.T, r *relayRig, batchID string, timeout time.Duration, until func(switchItemReport) bool) switchItemReport {
	t.Helper()
	var item switchItemReport
	pollUntil(t, timeout, func() bool {
		item = pollSwitchItem(t, r, batchID)
		return until(item)
	})
	return item
}

// The two traffic paths (relay from another conversation, owner typing) must
// not write the resolved default model into a default-following segment while
// an explicit switch is queued. An explicitly picked segment is the control.
func TestQueuedSwitchPreservesDefaultModel(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit bool
		via      string // "relay" or "owner"
	}{
		{"default_follow_relay", false, "relay"},
		{"default_follow_owner", false, "owner"},
		{"explicit_model_relay", true, "relay"},
		{"explicit_model_owner", true, "owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			segModel, segEffort := "", ""
			if tc.explicit {
				segModel, segEffort = followDefaultModel, followDefaultEffort
			}
			r := setupFollowRig(t, segModel, segEffort)
			startServiceLoops(t, r)

			wantResolvedModel, wantResolvedEffort := followDefaultModel, followDefaultEffort
			r.status(proto.StatusWorking)

			const relayText = "follow switch relay"
			var ownerParams map[string]any
			if tc.via == "relay" {
				if res := r.relay(t, relayText); res.IsError {
					t.Fatalf("relay: %+v", res)
				}
			}
			batchID := submitSwitchBatch(t, r, "codex")

			// Baseline before the blocked edge delivers traffic: the turn record
			// must not change the segment or its pick version from here on.
			before := loadFollowSegment(t, r)

			// Publish the blocked device status. For the owner path, delay the
			// SessionsChanged wake until its turn record is durable: that wake
			// advances the switch and can hold the conversation row lock while
			// captureConfig writes, making the owner write-back racy.
			rows := r.status(proto.StatusBlocked)

			const ownerID = "owner-follow-switch-1"
			if tc.via == "owner" {
				var err error
				ownerParams, err = r.SendParams(t.Context(), assistant.SendParams{
					MachineID: "server", SessionID: "chat", Human: true,
					Params: map[string]any{"client_msg_id": ownerID, "text": "owner typed while blocked"},
				})
				if err != nil {
					t.Fatalf("SendParams owner: %v", err)
				}
				if got, _ := ownerParams["model"].(string); got != wantResolvedModel {
					t.Fatalf("resolved owner model = %q, want %q", got, wantResolvedModel)
				}
				if got, _ := ownerParams["effort"].(string); got != wantResolvedEffort {
					t.Fatalf("resolved owner effort = %q, want %q", got, wantResolvedEffort)
				}
				waitForOwnerLedger(t, r, ownerID)
				r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: rows})
			} else {
				r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: rows})
				sent := waitForSent(t, r, relayText)
				if sent.Model != wantResolvedModel || sent.Effort != wantResolvedEffort {
					t.Fatalf("delivered relay model/effort = %q/%q, want %q/%q",
						sent.Model, sent.Effort, wantResolvedModel, wantResolvedEffort)
				}
				waitForSystemLedger(t, r)
			}

			// The ledger row is written only after turn recording, so a status
			// refresh now advances the fence against the post-record settings.
			// Retry briefly in case a background advance holds the start lock.
			item := observeSwitch(t, r, batchID, 500*time.Millisecond, func(i switchItemReport) bool {
				return i.Outcome != "queued"
			})
			if item.Outcome != "queued" || item.Phase != "" {
				t.Fatalf("switch must stay queued while blocked: outcome=%q phase=%q reason=%q raw=%s",
					item.Outcome, item.Phase, item.Reason, item.Raw)
			}
			after := loadFollowSegment(t, r)
			assertFollowSegmentUnchanged(t, before, after)
			if !tc.explicit {
				if after.model != "" || after.effort != "" {
					t.Fatalf("default-follow segment was pinned to %q/%q", after.model, after.effort)
				}
			} else if after.model != segModel || after.effort != segEffort {
				t.Fatalf("explicit segment changed to %q/%q, want %q/%q",
					after.model, after.effort, segModel, segEffort)
			}

			// Release the blocker: the queued switch completes.
			r.SessionsChanged(t.Context(), assistant.DeviceSessions{
				MachineID: "server", Sessions: r.status(proto.StatusIdle),
			})
			r.settle(t, "queued switch settles after blocker clears", func() bool {
				return pollSwitchSettled(t, r, batchID) == "switched"
			})
			item = pollSwitchItem(t, r, batchID)
			if item.Outcome != "switched" {
				t.Fatalf("final switch outcome = %q phase=%q reason=%q raw=%s",
					item.Outcome, item.Phase, item.Reason, item.Raw)
			}

			if tc.via == "relay" {
				// The blocked relay was delivered exactly once to the old segment;
				// the switch does not redeliver it.
				if n := countSent(t, r, relayText); n != 1 {
					sent, _ := r.hub.sentTo("active")
					t.Fatalf("relay delivered %d times to active, want 1: %+v", n, sent)
				}
			}
		})
	}
}

// After the global default changes, a default-following conversation must
// resolve the new default on the next turn while its segment stays unpinned.
// An explicitly picked segment keeps its own model; an effort-only segment
// keeps its explicit effort while the model follows the default.
func TestRecordedTurnStillFollowsChangedDefault(t *testing.T) {
	for _, tc := range []struct {
		name       string
		via        string
		segModel   string
		segEffort  string
		wantFirst  modelEffort
		wantSecond modelEffort
	}{
		{
			name: "default_follow_owner", via: "owner",
			wantFirst:  modelEffort{followDefaultModel, followDefaultEffort},
			wantSecond: modelEffort{followNewModel, followNewEffort},
		},
		{
			name: "default_follow_relay", via: "relay",
			wantFirst:  modelEffort{followDefaultModel, followDefaultEffort},
			wantSecond: modelEffort{followNewModel, followNewEffort},
		},
		{
			name: "explicit_model_owner", via: "owner",
			segModel: followDefaultModel, segEffort: followDefaultEffort,
			wantFirst:  modelEffort{followDefaultModel, followDefaultEffort},
			wantSecond: modelEffort{followDefaultModel, followDefaultEffort},
		},
		{
			name: "explicit_model_relay", via: "relay",
			segModel: followDefaultModel, segEffort: followDefaultEffort,
			wantFirst:  modelEffort{followDefaultModel, followDefaultEffort},
			wantSecond: modelEffort{followDefaultModel, followDefaultEffort},
		},
		{
			name: "effort_only_follows_model", via: "owner",
			segEffort:  "low",
			wantFirst:  modelEffort{followDefaultModel, "low"},
			wantSecond: modelEffort{followNewModel, "low"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := setupFollowRig(t, tc.segModel, tc.segEffort)
			startServiceLoops(t, r)
			r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.status(proto.StatusIdle)})
			before := loadFollowSegment(t, r)

			lastSysID := ""
			sendOnce := func(id, text string) (model, effort string) {
				t.Helper()
				if tc.via == "owner" {
					params, err := r.SendParams(t.Context(), assistant.SendParams{
						MachineID: "server", SessionID: "chat", Human: true,
						Params: map[string]any{"client_msg_id": id, "text": text},
					})
					if err != nil {
						t.Fatalf("SendParams: %v", err)
					}
					waitForOwnerLedger(t, r, id)
					model, _ = params["model"].(string)
					effort, _ = params["effort"].(string)
					return
				}
				if res := r.relay(t, text); res.IsError {
					t.Fatalf("relay: %+v", res)
				}
				sent := waitForSent(t, r, text)
				var ledgerRow db.TurnExecution
				if lastSysID == "" {
					ledgerRow = waitForSystemLedger(t, r)
				} else {
					ledgerRow = waitForNewSystemLedger(t, r, lastSysID)
				}
				lastSysID = ledgerRow.ClientMsgID
				return sent.Model, sent.Effort
			}

			gotModel, gotEffort := sendOnce("follow-default-1", "first turn")
			if gotModel != tc.wantFirst.model || gotEffort != tc.wantFirst.effort {
				t.Fatalf("first turn resolved %q/%q, want %q/%q",
					gotModel, gotEffort, tc.wantFirst.model, tc.wantFirst.effort)
			}
			first := loadFollowSegment(t, r)
			if first.model != tc.segModel || first.effort != tc.segEffort {
				t.Fatalf("segment after first turn = %q/%q, want %q/%q",
					first.model, first.effort, tc.segModel, tc.segEffort)
			}

			setFollowDefault(t, r, 3, followNewModel, followNewEffort)

			gotModel, gotEffort = sendOnce("follow-default-2", "second turn")
			if gotModel != tc.wantSecond.model || gotEffort != tc.wantSecond.effort {
				t.Fatalf("second turn resolved %q/%q, want %q/%q",
					gotModel, gotEffort, tc.wantSecond.model, tc.wantSecond.effort)
			}
			second := loadFollowSegment(t, r)
			if second.model != tc.segModel || second.effort != tc.segEffort {
				t.Fatalf("segment after default change = %q/%q, want %q/%q",
					second.model, second.effort, tc.segModel, tc.segEffort)
			}
			assertFollowSegmentUnchanged(t, before, second)
		})
	}
}

type modelEffort struct{ model, effort string }

// setPickRetry performs a settings edit, retrying only the short NOWAIT lock
// conflict a concurrent switch advance can hold.
func setPickRetry(t *testing.T, r *relayRig, pick db.ConversationPick) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		err := r.st.SetConversationPick(t.Context(), "server", "chat", 2, pick)
		if err == nil {
			return
		}
		if !errors.Is(err, db.ErrConversationRowLocked) {
			t.Fatalf("set conversation pick: %v", err)
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("set conversation pick: %v", err)
		}
	}
}

// A genuine independent model edit must still trip the queued-switch fence.
func TestQueuedSwitchRejectsRealModelEdit(t *testing.T) {
	r := setupFollowRig(t, "", "")
	startServiceLoops(t, r)
	r.status(proto.StatusWorking)
	r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.status(proto.StatusWorking)})

	batchID := submitSwitchBatch(t, r, "codex")
	rows := r.status(proto.StatusBlocked)
	r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: rows})

	// Real settings change: a new pick on the same active segment bumps the
	// version and changes the execution the batch was created against.
	setPickRetry(t, r, db.ConversationPick{
		Launcher: "claude", Model: "claude-opus-4-8", Effort: "medium",
	})

	// A status refresh advances the switch and rechecks the pick fence.
	item := observeSwitch(t, r, batchID, 10*time.Second, func(i switchItemReport) bool {
		return i.Settled
	})
	if item.Outcome != "refused" || item.Phase != "rejected" {
		t.Fatalf("real edit must reject the queued switch: outcome=%q phase=%q raw=%s",
			item.Outcome, item.Phase, item.Raw)
	}
	after := loadFollowSegment(t, r)
	if after.model != "claude-opus-4-8" || after.effort != "medium" {
		t.Fatalf("user's new model was not preserved: %q/%q", after.model, after.effort)
	}
}

// A temporary fallback launcher or a direction-pinned launcher may carry one
// turn, but turn recording must not persist that execution choice into the
// segment or bump its pick version.
func TestRelayTemporaryLauncherAndDirectionPinDoNotChangePick(t *testing.T) {
	for _, tc := range []struct {
		name        string
		substitutes []string
		pin         string
	}{
		{name: "temporary_launcher_fallback", substitutes: []string{"gw-key"}},
		{name: "direction_pinned_model", pin: "gw-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelayRig(t, "claude", "codex", tc.substitutes, tc.pin)
			r.hub.engines["codex"] = "codex"
			startServiceLoops(t, r)
			r.SessionsChanged(t.Context(), assistant.DeviceSessions{
				MachineID: "server", Sessions: r.status(proto.StatusIdle),
			})

			before := loadFollowSegment(t, r)
			const text = "temporary routing turn"
			if res := r.relay(t, text); res.IsError {
				t.Fatalf("relay: %+v", res)
			}
			sent := waitForSent(t, r, text)
			if sent.Launcher != "gw-key" {
				t.Fatalf("temporary route launcher = %q, want gw-key", sent.Launcher)
			}
			waitForSystemLedger(t, r)

			after := loadFollowSegment(t, r)
			if after != before {
				t.Fatalf("temporary/pinned route changed conversation settings:\nbefore=%+v\nafter =%+v", before, after)
			}
		})
	}
}
