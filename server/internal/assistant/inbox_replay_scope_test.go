//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestInboxReplayScopesMaintenanceToSelectedItem(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	selected := replayScopeItem("selected", "example", "thread:selected", "last:selected", "Old connector name", now)
	muted := replayScopeItem("muted", "example", "thread:muted", "last:muted", "Old connector name", now)
	muted.Connector.Tags = []connector.Tag{{Key: connector.TagRepo, Value: "org/private", Name: "org/private"}}
	orphan := replayScopeItem("merged", "example", "thread:merged", "last:merged", "Old connector name", now)
	orphan.MergedInto = "forgotten-survivor"
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[selected.ID], h.Service.inbox.look().Items()[muted.ID] = selected, muted
	h.Service.inbox.look().Items()[orphan.ID] = orphan
	h.Service.inbox.sources.RecordReads(assistantwire.InboxRound{Sources: []assistantwire.InboxSource{{ID: "unrelated", ReadError: assistantwire.ReadTimeout}},
		Mail: &assistantwire.InboxMailRead{Failed: []assistantwire.InboxMailFailed{{ID: "acc-work", Email: "work@example.com", ReadError: assistantwire.ReadFailed, Notice: assistantwire.MailReadVisible}}}})
	h.Service.inbox.look().SetMutes([]ledger.InboxMute{{ID: "mute-1", Source: "example", Tag: connector.TagRepo, Value: "org/private", Name: "org/private"}})
	h.Service.inbox.Release()
	heldBack(h, 3)

	r := assistantwire.InboxRound{Round: roundPoll, Replay: true, Names: map[string]string{"example": "Renamed connector"}, Sources: []assistantwire.InboxSource{
		{ID: "example", Name: "Renamed connector", Things: []connector.InboxThing{{Thread: "thread:selected", Last: "last:selected", At: now}}},
		{ID: "unrelated", Name: "Unrelated", ReadError: assistantwire.ReadFailed},
	}}
	if err := h.Service.InboxCollected(ctx, r); err != nil {
		t.Fatal(err)
	}
	held := h.Service.inbox.sorter.Held()
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if readErrsOf(&h.Service.inbox)["unrelated"] != assistantwire.ReadTimeout || len(readErrsOf(&h.Service.inbox)) != 1 {
		t.Fatalf("connector read errors changed: %v", readErrsOf(&h.Service.inbox))
	}
	wantMailErrs := map[string]assistantwire.InboxMailFailed{"acc-work": {ID: "acc-work", Email: "work@example.com", ReadError: assistantwire.ReadFailed, Notice: assistantwire.MailReadVisible}}
	if !reflect.DeepEqual(mailErrsOf(&h.Service.inbox), wantMailErrs) {
		t.Fatalf("mail read errors changed: %v", mailErrsOf(&h.Service.inbox))
	}
	if x := held["extension"]; len(held) != 1 || x.Name() != "Extension" || x.Waiting() != 3 || x.State() != assist.Paused || x.Reason() != "busy" {
		t.Fatalf("held triage state changed: %v", held)
	}
	if !muted.Open() || muted.AccountName != "Old connector name" {
		t.Fatalf("unrelated muted item changed: %+v", muted)
	}
	if orphan.MergedInto != "forgotten-survivor" {
		t.Fatalf("replay released an unrelated merged item: %+v", orphan)
	}
}

// heldBack has a round hold back waiting new items of "extension".
func heldBack(h *inboxHub, waiting int) {
	round := h.Service.inbox.BeginRound(false)
	h.Service.inbox.ReadSource("extension", "Extension")
	h.Service.inbox.EndRound()
	h.Service.inbox.sorter.HoldBack(round, map[string]assist.Held{"extension": assist.NewHeld(waiting, assist.Paused, "busy")})
}

func TestInboxZeroTargetReplayPreservesInboxState(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	item := replayScopeItem("unmatched", "example", "thread:existing", "last:existing", "Existing name", now)
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[item.ID] = item
	h.Service.inbox.sources.RecordReads(assistantwire.InboxRound{Sources: []assistantwire.InboxSource{{ID: "unrelated", ReadError: assistantwire.ReadTimeout}},
		Mail: &assistantwire.InboxMailRead{Failed: []assistantwire.InboxMailFailed{{ID: "acc-work", Email: "work@example.com", ReadError: assistantwire.ReadFailed, Notice: assistantwire.MailReadVisible}}}})
	h.Service.inbox.look().SetMutes([]ledger.InboxMute{{ID: "mute-1", Source: "example", Tag: connector.TagRepo, Value: "org/private", Name: "org/private"}})
	h.Service.inbox.Release()
	heldBack(h, 2)

	r := assistantwire.InboxRound{Round: roundPoll, Replay: true, Names: map[string]string{"example": "New name"}, Sources: []assistantwire.InboxSource{{
		ID: "example", Name: "New name", Things: []connector.InboxThing{},
	}}}
	if err := h.Service.InboxCollected(ctx, r); err != nil {
		t.Fatal(err)
	}
	held := h.Service.inbox.sorter.Held()
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if len(h.Service.inbox.look().Items()) != 1 || h.Service.inbox.look().Items()[item.ID] != item || item.AccountName != "Existing name" || !item.Open() {
		t.Fatalf("zero-target replay changed item: %+v", item)
	}
	if readErrsOf(&h.Service.inbox)["unrelated"] != assistantwire.ReadTimeout || len(readErrsOf(&h.Service.inbox)) != 1 ||
		len(mailErrsOf(&h.Service.inbox)) != 1 || mailErrsOf(&h.Service.inbox)["acc-work"].ReadError != assistantwire.ReadFailed ||
		held["extension"].Waiting() != 2 || len(h.Service.inbox.look().Mutes()) != 1 {
		t.Fatalf("zero-target replay changed state: connector errors=%v mail errors=%v held=%v mutes=%v",
			readErrsOf(&h.Service.inbox), mailErrsOf(&h.Service.inbox), held, h.Service.inbox.look().Mutes())
	}
}

func TestInboxExplicitGlobalMuteIgnoresConcurrentReplayScope(t *testing.T) {
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	one := replayScopeItem("global-mute-one", "example", "thread:one", "last:one", "Example", now)
	two := replayScopeItem("global-mute-two", "example", "thread:two", "last:two", "Example", now)
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[one.ID], h.Service.inbox.look().Items()[two.ID] = one, two
	h.Service.inbox.look().SetMutes([]ledger.InboxMute{{ID: "mute-1", Source: "example", Tag: connector.TagRepo, Value: "org/private", Name: "org/private"}})
	h.Service.inbox.BeginRound(true).Select(one.ID)
	h.Service.inbox.Release()
	_, applied, err := h.Service.inbox.AddMute(context.Background(), ledger.InboxMute{ID: "mute-1", Source: "example", Tag: connector.TagRepo, Value: "org/private", Name: "org/private"})
	if err != nil {
		t.Fatalf("add global mute: %v", err)
	}
	if applied != 2 || one.Open() || two.Open() {
		t.Fatalf("explicit global mute only filed the replay-selected item: writes=%d first=%v second=%v", applied, one.Open(), two.Open())
	}
}

func TestInboxReplayOnlyHandsSelectedLarkBotMentionToMain(t *testing.T) {
	h, _, _ := handoffHub(t)
	now := time.Now()
	selected := replayScopeItem("selected-handoff", "larkcli", "thread:selected", "last:selected", "Lark", now)
	selected.Kind, selected.Tier, selected.Context = "bot_handoff", record.TierFYI, "selected bot mention"
	unrelated := replayScopeItem("unrelated-handoff", "larkcli", "thread:unrelated", "last:unrelated", "Lark", now)
	unrelated.Kind, unrelated.Tier, unrelated.Context = "bot_handoff", record.TierFYI, "unrelated pending bot mention"
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[selected.ID], h.Service.inbox.look().Items()[unrelated.ID] = selected, unrelated
	h.Service.inbox.Release()

	err := h.Service.InboxCollected(context.Background(), assistantwire.InboxRound{Round: roundPoll, Replay: true,
		Sources: []assistantwire.InboxSource{{ID: "larkcli", Trusted: true, Name: "Lark", Things: []connector.InboxThing{{
			Thread: "thread:selected", Last: "last:selected", At: now,
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for len(toMain(h.f)) == 0 && time.Now().Before(deadline) {
		<-tick.C
	}
	if sent := toMain(h.f); len(sent) != 1 || sent[0] == "" || sent[0] == unrelated.Context {
		t.Fatalf("main sends = %v", sent)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if len(selected.Handoffs) != 1 || len(unrelated.Handoffs) != 0 {
		t.Fatalf("selected handoffs=%+v unrelated handoffs=%+v", selected.Handoffs, unrelated.Handoffs)
	}
}

func TestInboxReplayDoesNotRetierOrRewindNewerConnectorItem(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	newestAt := time.Now()
	item := replayScopeItem("newer", "example", "thread:build", "last:newer", "Example", newestAt)
	item.Tier, item.Reason, item.Count = record.TierAction, "newest decision", 4
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[item.ID] = item
	h.Service.inbox.Release()

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{name: "older", at: newestAt.Add(-time.Minute)},
		{name: "equal timestamp", at: newestAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := h.Service.InboxCollected(ctx, assistantwire.InboxRound{Round: roundPoll, Replay: true, Sources: []assistantwire.InboxSource{{
				ID: "example", Name: "Changed name", Things: []connector.InboxThing{{Thread: "thread:build", Last: "last:old-replay", At: tc.at, Tier: connector.TierFYI, Why: "stale tier"}},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			h.Service.inbox.Hold()
			defer h.Service.inbox.Release()
			if item.Last != "last:newer" || !item.UpdatedAt.Equal(newestAt) || item.Tier != record.TierAction || item.Reason != "newest decision" || item.Count != 4 || item.AccountName != "Example" {
				t.Fatalf("stale replay changed the newer item: %+v", item)
			}
		})
	}
}

func TestRecoveredReplayQueuesOnlySelectedOldActionWithOriginalDate(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	now := time.Now()
	started := now.Add(-4*24*time.Hour - 15*time.Minute)
	updated := now.Add(-4 * 24 * time.Hour)
	selected := replayScopeItem("recovered-old", "example", "thread:old", "last:old", "Example", updated)
	selected.StartedAt, selected.UpdatedAt, selected.Context, selected.TriagedAt = started, updated, "old selected action context", selected.Last
	recent := replayScopeItem("unrelated-recent", "example", "thread:recent", "last:recent", "Example", now.Add(-time.Minute))
	recent.Context, recent.TriagedAt = "unrelated recent action context", recent.Last
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[selected.ID], h.Service.inbox.look().Items()[recent.ID] = selected, recent
	h.Service.inbox.Release()

	h.Service.inbox.handing.Lock()
	t.Cleanup(func() { h.Service.inbox.handing.Unlock() })
	h.Service.handleRecoveredInbox(ctx, []inboxMove{source.NewMove(selected.ID, selected.Last)})
	deadline := time.Now().Add(time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for time.Now().Before(deadline) {
		h.Service.inbox.Hold()
		queued := selected.Agent != nil && selected.Agent.State == record.AgentQueued && selected.Agent.Of == selected.Last
		h.Service.inbox.Release()
		if queued {
			break
		}
		<-tick.C
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if selected.Agent == nil || selected.Agent.State != record.AgentQueued || selected.Agent.Of != selected.Last {
		t.Fatalf("old selected action was not queued: %+v", selected.Agent)
	}
	if recent.Agent != nil {
		t.Fatalf("unrelated recent action was queued: %+v", recent.Agent)
	}
	if !selected.StartedAt.Equal(started) || !selected.UpdatedAt.Equal(updated) {
		t.Fatalf("recovery changed the selected item's dates: started=%s updated=%s", selected.StartedAt, selected.UpdatedAt)
	}
}

func TestRecoveredReplayDoesNothingWhenTwinIsDisabled(t *testing.T) {
	h := newInboxHub(t)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	updated := time.Now().Add(-4 * 24 * time.Hour)
	selected := replayScopeItem("disabled-old", "example", "thread:old", "last:old", "Example", updated)
	selected.Context, selected.TriagedAt = "old selected action context", selected.Last
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[selected.ID] = selected
	h.Service.inbox.Release()

	h.Service.handleRecoveredInbox(ctx, []inboxMove{source.NewMove(selected.ID, selected.Last)})
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if selected.Agent != nil || selected.Handling != nil || !selected.UpdatedAt.Equal(updated) {
		t.Fatalf("disabled twin changed recovered item: agent=%+v handling=%+v updated=%s", selected.Agent, selected.Handling, selected.UpdatedAt)
	}
}

func replayScopeItem(id, source, thread, last, name string, at time.Time) *record.InboxItem {
	return &record.InboxItem{ID: id, Source: source, Account: source, AccountName: name, Kind: "build", Last: last, SourceTrusted: boolPtr(source == "larkcli"),
		StartedAt: at, UpdatedAt: at, Count: 1, Tier: record.TierAction,
		Connector: &InboxConnector{Thread: thread, Tags: []connector.Tag{{Key: connector.TagRepo, Value: "org/private", Name: "org/private"}}}}
}
