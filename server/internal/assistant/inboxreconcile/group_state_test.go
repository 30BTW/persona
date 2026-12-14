package inboxreconcile_test

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDecideGroupReadAction(t *testing.T) {
	if got := inboxreconcile.GroupReadRecordOnly().String(); got != "record_only" {
		t.Fatalf("GroupReadRecordOnly.String() = %q, want record_only", got)
	}
	if got := inboxreconcile.GroupReadWake().String(); got != "wake" {
		t.Fatalf("GroupReadWake.String() = %q, want wake", got)
	}
	if got := inboxreconcile.GroupReadFile().String(); got != "file" {
		t.Fatalf("GroupReadFile.String() = %q, want file", got)
	}
	var zero inboxreconcile.GroupReadAction
	if got := zero.String(); got != "invalid" {
		t.Fatalf("zero GroupReadAction.String() = %q, want invalid", got)
	}

	cases := []struct {
		name             string
		ownOrSelfReplied bool
		hasSuggestion    bool
		handlingActive   bool
		hasConversation  bool
		twinEnabled      bool
		hasFollow        bool
		hasPendingWake   bool
		tier             string
		want             inboxreconcile.GroupReadAction
	}{
		// Rule 1: own send or already self-replied always records Read only.
		{"own_or_self_replied_action_with_conv", true, false, false, true, true, false, false, assistant.TierAction, inboxreconcile.GroupReadRecordOnly()},
		{"own_or_self_replied_fyi_no_conv", true, false, false, false, false, false, false, assistant.TierFYI, inboxreconcile.GroupReadRecordOnly()},
		{"own_or_self_replied_noise_with_conv", true, false, false, true, true, false, false, assistant.TierNoise, inboxreconcile.GroupReadRecordOnly()},

		// Rule 2: pending suggestion (any kind, including FYI conclusion or legacy draft) records Read only.
		{"pending_suggestion_action_twin_on", false, true, false, true, true, false, false, assistant.TierAction, inboxreconcile.GroupReadRecordOnly()},
		{"pending_suggestion_untriaged_twin_on", false, true, false, true, true, false, false, "", inboxreconcile.GroupReadRecordOnly()},
		{"pending_suggestion_fyi_conclusion_with_conv", false, true, false, true, true, false, false, assistant.TierFYI, inboxreconcile.GroupReadRecordOnly()},
		{"pending_suggestion_fyi_conclusion_twin_off", false, true, false, true, false, false, false, assistant.TierFYI, inboxreconcile.GroupReadRecordOnly()},
		{"pending_suggestion_noise_no_conv", false, true, false, false, false, false, false, assistant.TierNoise, inboxreconcile.GroupReadRecordOnly()},

		// Rule 3: active handling (looking, waiting, agent, active slot) records Read only.
		{"handling_active_action", false, false, true, true, true, false, false, assistant.TierAction, inboxreconcile.GroupReadRecordOnly()},
		{"handling_active_untriaged", false, false, true, true, true, false, false, "", inboxreconcile.GroupReadRecordOnly()},
		{"handling_active_fyi_must_not_file", false, false, true, true, true, false, false, assistant.TierFYI, inboxreconcile.GroupReadRecordOnly()},
		{"handling_active_noise_must_not_file", false, false, true, true, false, false, false, assistant.TierNoise, inboxreconcile.GroupReadRecordOnly()},
		{"handling_active_fyi_no_conv_must_not_file", false, false, true, false, true, false, false, assistant.TierFYI, inboxreconcile.GroupReadRecordOnly()},

		// Rule 4: non-active FYI/Noise without suggestion, follow-up, or pending wake files regardless of conv or twin.
		{"fyi_with_conv_twin_on_files", false, false, false, true, true, false, false, assistant.TierFYI, inboxreconcile.GroupReadFile()},
		{"fyi_with_conv_twin_off_files", false, false, false, true, false, false, false, assistant.TierFYI, inboxreconcile.GroupReadFile()},
		{"fyi_no_conv_twin_on_files", false, false, false, false, true, false, false, assistant.TierFYI, inboxreconcile.GroupReadFile()},
		{"fyi_no_conv_twin_off_files", false, false, false, false, false, false, false, assistant.TierFYI, inboxreconcile.GroupReadFile()},
		{"noise_with_conv_twin_on_files", false, false, false, true, true, false, false, assistant.TierNoise, inboxreconcile.GroupReadFile()},
		{"noise_with_conv_twin_off_files", false, false, false, true, false, false, false, assistant.TierNoise, inboxreconcile.GroupReadFile()},
		{"noise_no_conv_twin_off_files", false, false, false, false, false, false, false, assistant.TierNoise, inboxreconcile.GroupReadFile()},

		// Rule 4 guards -> fall through to Rule 6 (RecordOnly) when follow or pending wake exists.
		{"fyi_with_follow_record_only", false, false, false, true, true, true, false, assistant.TierFYI, inboxreconcile.GroupReadRecordOnly()},
		{"fyi_no_conv_with_follow_record_only", false, false, false, false, false, true, false, assistant.TierFYI, inboxreconcile.GroupReadRecordOnly()},
		{"noise_with_pending_wake_record_only", false, false, false, true, true, false, true, assistant.TierNoise, inboxreconcile.GroupReadRecordOnly()},
		{"fyi_with_pending_wake_no_conv_record_only", false, false, false, false, true, false, true, assistant.TierFYI, inboxreconcile.GroupReadRecordOnly()},

		// Rule 5: non-active Action/untriaged with conv and twin on wakes.
		{"action_with_conv_twin_on_wakes", false, false, false, true, true, false, false, assistant.TierAction, inboxreconcile.GroupReadWake()},
		{"action_with_follow_and_conv_twin_on_wakes", false, false, false, true, true, true, false, assistant.TierAction, inboxreconcile.GroupReadWake()},
		{"action_with_pending_wake_and_conv_twin_on_wakes", false, false, false, true, true, false, true, assistant.TierAction, inboxreconcile.GroupReadWake()},
		{"untriaged_with_conv_twin_on_wakes", false, false, false, true, true, false, false, "", inboxreconcile.GroupReadWake()},

		// Rule 6: otherwise record Read only.
		{"action_no_conv_record_only", false, false, false, false, true, false, false, assistant.TierAction, inboxreconcile.GroupReadRecordOnly()},
		{"action_with_conv_twin_off_record_only", false, false, false, true, false, false, false, assistant.TierAction, inboxreconcile.GroupReadRecordOnly()},
		{"untriaged_no_conv_record_only", false, false, false, false, true, false, false, "", inboxreconcile.GroupReadRecordOnly()},
		{"untriaged_twin_off_record_only", false, false, false, true, false, false, false, "", inboxreconcile.GroupReadRecordOnly()},
		{"unknown_tier_record_only", false, false, false, true, true, false, false, "unknown", inboxreconcile.GroupReadRecordOnly()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := inboxreconcile.DecideGroupReadAction(
				tc.ownOrSelfReplied, tc.hasSuggestion, tc.handlingActive,
				tc.hasConversation, tc.twinEnabled, tc.hasFollow, tc.hasPendingWake, tc.tier,
			)
			if got != tc.want {
				t.Fatalf("DecideGroupReadAction() = %v, want %v", got, tc.want)
			}
		})
	}
}

const (
	groupStateTestSource = "example-chat"
	groupStateTestThread = "chat:synthetic-room"
	groupStateTestLast   = "m10"
)

func seedOpenGroupedStateItem(t *testing.T, st *failingReconcileStore, id, kind, tier string, overrides map[string]any) {
	t.Helper()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	row := map[string]any{
		"id":         id,
		"source":     groupStateTestSource,
		"kind":       kind,
		"account":    "example",
		"title":      "Synthetic thread",
		"sender":     "Alex",
		"preview":    "Please review the summary",
		"count":      2,
		"last":       groupStateTestLast,
		"triaged_at": groupStateTestLast,
		"triaged_by": "model",
		"tier":       tier,
		"summary":    "Synthetic summary",
		"context":    "Alex: Please review the summary",
		"started_at": now.Add(-time.Hour),
		"updated_at": now,
		"meta":       json.RawMessage(`{"messages":["m10"]}`),
		"group":      map[string]any{"connector": groupStateTestSource, "thread": groupStateTestThread},
		"chain":      []map[string]any{{"id": "c1", "at": now, "kind": assistant.ChainReceived, "text": "Received message"}},
		"chain_seq":  1,
		"handling": map[string]any{
			"owner":      assistant.HandlingOwner,
			"state":      assistant.HandlingDone,
			"machine_id": "server",
			"session_id": "s-existing",
			"since":      now,
		},
		"agent": map[string]any{
			"state":      assistant.AgentSkipped,
			"machine_id": "server",
			"session_id": "s-existing",
			"of":         groupStateTestLast,
			"wake":       false,
		},
	}
	for k, v := range overrides {
		if v == nil {
			delete(row, k)
		} else {
			row[k] = v
		}
	}
	seedInboxItemJSON(t, st, row)
}

func collectGroupStateReport(t *testing.T, svc *assistant.Service, seq uint64, id, kind string, read bool, done string) {
	t.Helper()
	err := svc.InboxCollected(t.Context(), w.InboxRound{
		Epoch: "ep-group-state",
		Seq:   seq,
		Round: w.RoundPoll,
		Names: map[string]string{groupStateTestSource: "Example Chat"},
		Sources: []w.InboxSource{{
			ID:    groupStateTestSource,
			Name:  "Example Chat",
			Group: true,
			Things: []connector.InboxThing{{
				Thread: groupStateTestThread,
				Kind:   kind,
				ID:     id,
				Group:  &connector.ThingGroup{Batch: "", New: []string{}},
				Read:   read,
				Done:   done,
				At:     time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC),
				Last:   groupStateTestLast,
			}},
		}},
	})
	if err != nil {
		t.Fatalf("InboxCollected(seq=%d): %v", seq, err)
	}
}

func safeTestLogf(t *testing.T) func(string, ...any) {
	t.Helper()
	var mu sync.Mutex
	closed := false
	t.Cleanup(func() {
		mu.Lock()
		closed = true
		mu.Unlock()
	})
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !closed {
			t.Logf(format, args...)
		}
	}
}

func newGroupStateTestService(t *testing.T, st *failingReconcileStore, twinEnabled bool) (*assistant.Service, *deliveryTestHub) {
	t.Helper()
	hub := newDeliveryTestHub(proto.Session{
		MachineID:    "server",
		SessionID:    "s-existing",
		Assistant:    true,
		Status:       proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
	})
	hub.agentDisabled = !twinEnabled
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	return svc, hub
}

func TestGroupStateReadOnlyWithPendingSuggestionDoesNotWakeOrRetract(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 10, 0, 0, time.UTC)
	cases := []struct {
		name           string
		kind           string
		tier           string
		overrides      map[string]any
		wantHandling   string
		wantLegacyOnly bool
	}{
		{
			name: "suggest_todo_dm",
			kind: assistant.KindDM,
			tier: assistant.TierAction,
			overrides: map[string]any{
				"suggest_seq": 1,
				"suggestion": map[string]any{
					"version": 1,
					"kind":    assistant.SuggestTodo,
					"text":    "Prepare synthetic checklist",
					"at":      now,
				},
			},
			wantHandling: assistant.HandlingDone,
		},
		{
			name: "suggest_reply_group",
			kind: assistant.KindGroup,
			tier: assistant.TierAction,
			overrides: map[string]any{
				"suggest_seq": 1,
				"suggestion": map[string]any{
					"version": 1,
					"kind":    assistant.SuggestReply,
					"text":    "Synthetic suggested reply",
					"at":      now,
				},
			},
			wantHandling: assistant.HandlingDone,
		},
		{
			name: "suggest_agent_mention",
			kind: assistant.KindMention,
			tier: assistant.TierAction,
			overrides: map[string]any{
				"suggest_seq": 1,
				"suggestion": map[string]any{
					"version": 1,
					"kind":    assistant.SuggestAgent,
					"text":    "Investigate synthetic regression",
					"at":      now,
				},
			},
			wantHandling: assistant.HandlingDone,
		},
		{
			name: "suggest_handoff_bot",
			kind: assistant.KindBot,
			tier: assistant.TierAction,
			overrides: map[string]any{
				"suggest_seq": 1,
				"suggestion": map[string]any{
					"version":    1,
					"kind":       assistant.SuggestHandoff,
					"text":       "Hand off to synthetic conversation",
					"machine_id": "server",
					"session_id": "s-target",
					"at":         now,
				},
			},
			wantHandling: assistant.HandlingDone,
		},
		{
			name: "suggest_conclusion_fyi_stays_open",
			kind: assistant.KindDM,
			tier: assistant.TierFYI,
			overrides: map[string]any{
				"suggest_seq": 1,
				"suggestion": map[string]any{
					"version": 1,
					"kind":    assistant.SuggestConclusion,
					"text":    "Synthetic FYI summary for owner review",
					"at":      now,
				},
			},
			wantHandling: assistant.HandlingDone,
		},
		{
			name: "legacy_agent_drafted_no_handling",
			kind: assistant.KindGroup,
			tier: assistant.TierAction,
			overrides: map[string]any{
				"handling": nil,
				"agent": map[string]any{
					"state":      assistant.AgentDrafted,
					"machine_id": "server",
					"session_id": "s-existing",
					"of":         groupStateTestLast,
					"draft":      "Synthetic legacy draft",
					"drafted_at": now,
				},
			},
			wantLegacyOnly: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &failingReconcileStore{}
			itemID := "event-" + tc.name
			seedOpenGroupedStateItem(t, st, itemID, tc.kind, tc.tier, tc.overrides)
			svc, hub := newGroupStateTestService(t, st, true)

			collectGroupStateReport(t, svc, 1, itemID, tc.kind, true, "")
			// Repeating the identical report must stay idempotent and trigger no wake.
			collectGroupStateReport(t, svc, 2, itemID, tc.kind, true, "")

			it := readStoredInboxItem(t, st, itemID)
			if !it.Read {
				t.Fatal("read-only report did not set Read=true")
			}
			if it.DoneAt != nil || it.DoneBy != "" {
				t.Fatalf("read-only report archived item with pending suggestion: done_at=%v done_by=%q", it.DoneAt, it.DoneBy)
			}
			if tc.wantLegacyOnly {
				if it.Handling != nil {
					t.Fatalf("legacy draft unexpectedly gained handling: %+v", it.Handling)
				}
				if it.Agent == nil || it.Agent.State != assistant.AgentDrafted || it.Agent.Draft != "Synthetic legacy draft" {
					t.Fatalf("legacy draft was modified: %+v", it.Agent)
				}
			} else {
				if it.Handling == nil || it.Handling.State != tc.wantHandling {
					t.Fatalf("handling = %+v, want %q", it.Handling, tc.wantHandling)
				}
				if it.Suggestion == nil {
					t.Fatal("read-only report retracted pending Suggestion")
				}
			}
			if it.Agent == nil || it.Agent.Wake || len(it.Agent.Pending) != 0 || it.Agent.DeferredAt != nil {
				t.Fatalf("read-only report queued a wake despite pending suggestion: %+v", it.Agent)
			}
			hub.mu.Lock()
			sends := hub.sendCalls
			hub.mu.Unlock()
			if sends != 0 {
				t.Fatalf("hub.sendCalls = %d, want 0", sends)
			}
		})
	}
}

func TestGroupStateRepliedStillWakesAndSupersedesSuggestion(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 10, 0, 0, time.UTC)
	for _, kind := range []string{assistant.SuggestTodo, assistant.SuggestReply} {
		t.Run(kind, func(t *testing.T) {
			st := &failingReconcileStore{}
			itemID := "event-replied-" + kind
			seedOpenGroupedStateItem(t, st, itemID, assistant.KindDM, assistant.TierAction, map[string]any{
				"suggest_seq": 1,
				"suggestion": map[string]any{
					"version": 1,
					"kind":    kind,
					"text":    "Superseded synthetic suggestion",
					"at":      now,
				},
			})
			svc, hub := newGroupStateTestService(t, st, true)

			collectGroupStateReport(t, svc, 1, itemID, assistant.KindDM, true, connector.DoneReplied)

			waitUntil(t, 5*time.Second, "self_replied wake delivered", func() bool {
				hub.mu.Lock()
				sends := hub.sendCalls
				hub.mu.Unlock()
				if sends != 1 {
					return false
				}
				it := readStoredInboxItem(t, st, itemID)
				return it.Agent != nil && !it.Agent.Wake && len(it.Agent.Pending) == 0
			})

			it := readStoredInboxItem(t, st, itemID)
			if it.DoneAt != nil || it.DoneBy != "" {
				t.Fatalf("handled reply archived item: done_at=%v done_by=%q", it.DoneAt, it.DoneBy)
			}
			if it.Suggestion != nil {
				t.Fatalf("replied did not clear superseded suggestion: %+v", it.Suggestion)
			}
			if it.RepliedOf != groupStateTestLast {
				t.Fatalf("replied_of = %q, want %q", it.RepliedOf, groupStateTestLast)
			}
			if !slices.ContainsFunc(it.Chain, func(e assistant.InboxChainEntry) bool {
				return e.Kind == assistant.ChainSelfReplied && e.Via == groupStateTestSource &&
					e.Link != nil && e.Link.Position == groupStateTestLast
			}) {
				t.Fatalf("missing self_replied chain entry: %+v", it.Chain)
			}
			if it.Handling == nil || it.Handling.State != assistant.HandlingLooking || it.Agent.Back != assistant.HandlingWaiting {
				t.Fatalf("handling=%+v agent.back=%q, want looking backed by waiting", it.Handling, it.Agent.Back)
			}
		})
	}
}

func readStoredAgentRaw(t *testing.T, st *failingReconcileStore, id string) struct {
	State     string     `json:"state"`
	SessionID string     `json:"session_id"`
	StartedAt *time.Time `json:"started_at"`
	Back      string     `json:"back"`
	Wake      bool       `json:"wake"`
	Pending   []struct {
		Name     string `json:"name"`
		Text     string `json:"text"`
		Deferred bool   `json:"deferred"`
	} `json:"pending"`
} {
	t.Helper()
	st.mu.RLock()
	raw := append([]byte(nil), st.items[id]...)
	st.mu.RUnlock()
	if len(raw) == 0 {
		t.Fatalf("missing stored item %q", id)
	}
	var env struct {
		Agent struct {
			State     string     `json:"state"`
			SessionID string     `json:"session_id"`
			StartedAt *time.Time `json:"started_at"`
			Back      string     `json:"back"`
			Wake      bool       `json:"wake"`
			Pending   []struct {
				Name     string `json:"name"`
				Text     string `json:"text"`
				Deferred bool   `json:"deferred"`
			} `json:"pending"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode stored agent %q: %v", id, err)
	}
	return env.Agent
}

func TestGroupStateReadOnlyDuringActiveHandlingRecordsOnly(t *testing.T) {
	startedAt := time.Now().UTC().Truncate(time.Second)
	cases := []struct {
		name               string
		tier               string
		overrides          map[string]any
		wantHandling       string
		wantAgentState     string
		wantSessionID      string
		wantBack           string
		wantWake           bool
		wantPendingName    string
		wantPendingText    string
		checkStartedAtKeep bool
	}{
		{
			name: "looking_action",
			tier: assistant.TierAction,
			overrides: map[string]any{
				"handling": map[string]any{
					"owner":      assistant.HandlingOwner,
					"state":      assistant.HandlingLooking,
					"machine_id": "server",
					"session_id": "s-existing",
					"since":      startedAt,
				},
				"agent": map[string]any{
					"state":      assistant.AgentRunning,
					"machine_id": "server",
					"session_id": "s-existing",
					"of":         groupStateTestLast,
					"started_at": startedAt,
				},
			},
			wantHandling:       assistant.HandlingLooking,
			wantAgentState:     assistant.AgentRunning,
			wantSessionID:      "s-existing",
			checkStartedAtKeep: true,
		},
		{
			name: "looking_preserves_pending_started_and_back",
			tier: assistant.TierAction,
			overrides: map[string]any{
				"handling": map[string]any{
					"owner":      assistant.HandlingOwner,
					"state":      assistant.HandlingLooking,
					"machine_id": "server",
					"session_id": "s-existing",
					"since":      startedAt,
				},
				"agent": map[string]any{
					"state":      assistant.AgentRunning,
					"machine_id": "server",
					"session_id": "s-existing",
					"of":         groupStateTestLast,
					"started_at": startedAt,
					"back":       assistant.HandlingWaiting,
					"wake":       true,
					"pending": []map[string]any{{
						"name":     prompts.NoteSelfReplied,
						"text":     "2026-12-10 09:00",
						"deferred": true,
					}},
				},
			},
			wantHandling:       assistant.HandlingLooking,
			wantAgentState:     assistant.AgentRunning,
			wantSessionID:      "s-existing",
			wantBack:           assistant.HandlingWaiting,
			wantWake:           true,
			wantPendingName:    prompts.NoteSelfReplied,
			wantPendingText:    "2026-12-10 09:00",
			checkStartedAtKeep: true,
		},
		{
			name: "looking_fyi_not_filed_mid_turn",
			tier: assistant.TierFYI,
			overrides: map[string]any{
				"handling": map[string]any{
					"owner":      assistant.HandlingOwner,
					"state":      assistant.HandlingLooking,
					"machine_id": "server",
					"session_id": "s-existing",
					"since":      startedAt,
				},
				"agent": map[string]any{
					"state":      assistant.AgentRunning,
					"machine_id": "server",
					"session_id": "s-existing",
					"of":         groupStateTestLast,
					"started_at": startedAt,
				},
			},
			wantHandling:       assistant.HandlingLooking,
			wantAgentState:     assistant.AgentRunning,
			wantSessionID:      "s-existing",
			checkStartedAtKeep: true,
		},
		{
			name: "legacy_running_fyi_not_filed_mid_turn",
			tier: assistant.TierFYI,
			overrides: map[string]any{
				"handling": nil,
				"agent": map[string]any{
					"state":      assistant.AgentRunning,
					"machine_id": "server",
					"session_id": "s-existing",
					"of":         groupStateTestLast,
					"started_at": startedAt,
				},
			},
			wantHandling:       "",
			wantAgentState:     assistant.AgentRunning,
			wantSessionID:      "s-existing",
			checkStartedAtKeep: true,
		},
		{
			name: "legacy_running_fyi_without_session_not_filed_mid_start",
			tier: assistant.TierFYI,
			overrides: map[string]any{
				"handling": nil,
				"agent": map[string]any{
					"state":      assistant.AgentRunning,
					"machine_id": "server",
					"session_id": "",
					"of":         groupStateTestLast,
					"started_at": startedAt,
				},
			},
			wantHandling:       "",
			wantAgentState:     assistant.AgentRunning,
			wantSessionID:      "",
			checkStartedAtKeep: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &failingReconcileStore{}
			itemID := "event-active-" + tc.name
			seedOpenGroupedStateItem(t, st, itemID, assistant.KindGroup, tc.tier, tc.overrides)
			svc, hub := newGroupStateTestService(t, st, true)
			hub.mu.Lock()
			hub.sessions["server"][0].Status = proto.StatusWorking
			hub.mu.Unlock()

			collectGroupStateReport(t, svc, 1, itemID, assistant.KindGroup, true, "")

			it := readStoredInboxItem(t, st, itemID)
			if !it.Read {
				t.Fatal("read-only report did not set Read=true")
			}
			if it.DoneAt != nil || it.DoneBy != "" {
				t.Fatalf("read-only report archived active item: done_at=%v done_by=%q", it.DoneAt, it.DoneBy)
			}
			if tc.wantHandling == "" {
				if it.Handling != nil {
					t.Fatalf("handling = %+v, want nil", it.Handling)
				}
			} else if it.Handling == nil || it.Handling.State != tc.wantHandling {
				t.Fatalf("handling = %+v, want %q", it.Handling, tc.wantHandling)
			}
			agent := readStoredAgentRaw(t, st, itemID)
			if agent.State != tc.wantAgentState || agent.SessionID != tc.wantSessionID {
				t.Fatalf("agent state/session = (%q, %q), want (%q, %q)", agent.State, agent.SessionID, tc.wantAgentState, tc.wantSessionID)
			}
			if tc.checkStartedAtKeep && (agent.StartedAt == nil || !agent.StartedAt.Equal(startedAt)) {
				t.Fatalf("agent.StartedAt = %v, want preserved %v", agent.StartedAt, startedAt)
			}
			if agent.Back != tc.wantBack || agent.Wake != tc.wantWake {
				t.Fatalf("agent back/wake = (%q, %v), want (%q, %v)", agent.Back, agent.Wake, tc.wantBack, tc.wantWake)
			}
			if tc.wantPendingName == "" {
				if len(agent.Pending) != 0 {
					t.Fatalf("active handling queued unexpected pending notes: %+v", agent.Pending)
				}
			} else if len(agent.Pending) != 1 || agent.Pending[0].Name != tc.wantPendingName || agent.Pending[0].Text != tc.wantPendingText {
				t.Fatalf("pre-existing pending notes mutated: got %+v, want single (%q, %q)", agent.Pending, tc.wantPendingName, tc.wantPendingText)
			}
			hub.mu.Lock()
			sends, starts := hub.sendCalls, hub.startCalls
			hub.mu.Unlock()
			if sends != 0 || starts != 0 {
				t.Fatalf("hub sends=%d starts=%d, want 0/0", sends, starts)
			}
		})
	}
}

func TestGroupStateReadOnlyNonActiveFYIAndNoiseFilingBoundary(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	checkAt := now.Add(2 * time.Hour)
	retryAfter := now.Add(time.Hour)
	cases := []struct {
		name           string
		tier           string
		twinEnabled    bool
		overrides      map[string]any
		wantFiled      bool
		wantAgentState string
	}{
		{
			name:        "fyi_with_conv_done_twin_on_files",
			tier:        assistant.TierFYI,
			twinEnabled: true,
			wantFiled:   true,
		},
		{
			name:        "noise_with_conv_done_twin_on_files",
			tier:        assistant.TierNoise,
			twinEnabled: true,
			wantFiled:   true,
		},
		{
			name:        "fyi_with_conv_done_twin_off_files",
			tier:        assistant.TierFYI,
			twinEnabled: false,
			wantFiled:   true,
		},
		{
			name:        "fyi_with_conv_failed_twin_on_files",
			tier:        assistant.TierFYI,
			twinEnabled: true,
			overrides: map[string]any{
				"handling": map[string]any{
					"owner":      assistant.HandlingOwner,
					"state":      assistant.HandlingFailed,
					"machine_id": "server",
					"session_id": "s-existing",
					"since":      now,
				},
			},
			wantFiled: true,
		},
		{
			name:        "fyi_with_follow_stays_open",
			tier:        assistant.TierFYI,
			twinEnabled: true,
			overrides: map[string]any{
				"follow": map[string]any{
					"who":      "Teammate",
					"next":     "Wait for confirmation",
					"check_at": checkAt,
				},
			},
			wantFiled: false,
		},
		{
			name:        "noise_with_deferred_wake_stays_open",
			tier:        assistant.TierNoise,
			twinEnabled: true,
			overrides: map[string]any{
				"agent": map[string]any{
					"state":       assistant.AgentSkipped,
					"machine_id":  "server",
					"session_id":  "s-existing",
					"of":          groupStateTestLast,
					"deferred_at": now,
				},
			},
			wantFiled: false,
		},
		{
			name:        "fyi_with_pending_wake_stays_open",
			tier:        assistant.TierFYI,
			twinEnabled: true,
			overrides: map[string]any{
				"agent": map[string]any{
					"state":      assistant.AgentSkipped,
					"machine_id": "server",
					"session_id": "s-existing",
					"of":         groupStateTestLast,
					"wake":       true,
				},
			},
			wantFiled: false,
		},
		{
			name:        "fyi_with_queued_agent_no_conv_stays_open",
			tier:        assistant.TierFYI,
			twinEnabled: true,
			overrides: map[string]any{
				"handling": nil,
				"agent": map[string]any{
					"state":       assistant.AgentQueued,
					"retry_after": retryAfter,
				},
			},
			wantFiled:      false,
			wantAgentState: assistant.AgentQueued,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &failingReconcileStore{}
			itemID := "event-fyi-" + tc.name
			seedOpenGroupedStateItem(t, st, itemID, assistant.KindGroup, tc.tier, tc.overrides)
			svc, hub := newGroupStateTestService(t, st, tc.twinEnabled)

			collectGroupStateReport(t, svc, 1, itemID, assistant.KindGroup, true, "")

			it := readStoredInboxItem(t, st, itemID)
			if !it.Read {
				t.Fatal("read-only report did not set Read=true")
			}
			if tc.wantFiled {
				if it.DoneAt == nil || it.DoneBy != connector.DoneRead {
					t.Fatalf("item not filed as read: done_at=%v done_by=%q", it.DoneAt, it.DoneBy)
				}
				if it.Agent != nil && (it.Agent.Wake || len(it.Agent.Pending) != 0) {
					t.Fatalf("filed FYI/noise item queued a wake or note: %+v", it.Agent)
				}
			} else {
				if it.DoneAt != nil || it.DoneBy != "" {
					t.Fatalf("guarded FYI/noise item was filed: done_at=%v done_by=%q", it.DoneAt, it.DoneBy)
				}
				if it.Agent != nil && len(it.Agent.Pending) != 0 {
					t.Fatalf("guarded FYI/noise item queued NoteSelfRead: %+v", it.Agent)
				}
				if tc.wantAgentState != "" && (it.Agent == nil || it.Agent.State != tc.wantAgentState) {
					t.Fatalf("agent = %+v, want state %q", it.Agent, tc.wantAgentState)
				}
			}
			hub.mu.Lock()
			sends, starts := hub.sendCalls, hub.startCalls
			hub.mu.Unlock()
			if sends != 0 || starts != 0 {
				t.Fatalf("hub sends=%d starts=%d, want 0/0", sends, starts)
			}
		})
	}
}

func TestGroupStateReadOnlyPreservesLegitimateActionSelfReadWake(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 10, 0, 0, time.UTC)
	wantReadNote := strings.TrimSpace(prompts.RenderInboxHandlingNote(prompts.NoteSelfRead, prompts.InboxHandlingNote{
		Language: "English",
		Owner:    "Owner",
	}))
	if wantReadNote == "" {
		t.Fatal("rendered NoteSelfRead must be non-empty")
	}

	cases := []struct {
		name     string
		tier     string
		handling string
	}{
		{"action_handling_done", assistant.TierAction, assistant.HandlingDone},
		{"action_handling_failed", assistant.TierAction, assistant.HandlingFailed},
		{"untriaged_handling_done", "", assistant.HandlingDone},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &failingReconcileStore{}
			itemID := "event-wake-" + tc.name
			seedOpenGroupedStateItem(t, st, itemID, assistant.KindGroup, tc.tier, map[string]any{
				"handling": map[string]any{
					"owner":      assistant.HandlingOwner,
					"state":      tc.handling,
					"machine_id": "server",
					"session_id": "s-existing",
					"since":      now,
				},
			})
			svc, hub := newGroupStateTestService(t, st, true)

			collectGroupStateReport(t, svc, 1, itemID, assistant.KindGroup, true, "")

			waitUntil(t, 5*time.Second, "self_read wake delivered", func() bool {
				hub.mu.Lock()
				sends := hub.sendCalls
				hub.mu.Unlock()
				if sends != 1 {
					return false
				}
				it := readStoredInboxItem(t, st, itemID)
				return it.Agent != nil && !it.Agent.Wake && len(it.Agent.Pending) == 0
			})

			it := readStoredInboxItem(t, st, itemID)
			if !it.Read || it.DoneAt != nil || it.DoneBy != "" {
				t.Fatalf("unexpected state after self_read wake: read=%v done_at=%v done_by=%q", it.Read, it.DoneAt, it.DoneBy)
			}
			if it.Handling == nil || it.Handling.State != assistant.HandlingLooking || it.Agent.Back != tc.handling {
				t.Fatalf("handling=%+v back=%q, want looking backed by %q", it.Handling, it.Agent.Back, tc.handling)
			}

			// Repeated identical read report must not queue another wake.
			collectGroupStateReport(t, svc, 2, itemID, assistant.KindGroup, true, "")

			hub.mu.Lock()
			sends := hub.sendCalls
			sentTexts := slices.Clone(hub.sentTexts)
			hub.mu.Unlock()
			if sends != 1 || len(sentTexts) != 1 || !strings.Contains(sentTexts[0], wantReadNote) {
				t.Fatalf("sends=%d texts=%v, want one NoteSelfRead (%q)", sends, sentTexts, wantReadNote)
			}
		})
	}
}
