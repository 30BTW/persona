//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/connector"
)

// fallbackTierPutEvent appends messages through the connector and then writes the returned thing directly. The
// optional adjustment lets a case remove the connector's explicit rule tier without replacing the rest of the fixture.
func fallbackTierPutEvent(t *testing.T, h *inboxHub, g *groupLark, it *record.InboxItem, e source.Planned, byModel bool, adjust func(*connector.InboxThing)) {
	t.Helper()
	if it.Group == nil {
		t.Fatal("the fallback-tier fixture has no conversation")
	}
	thing := fallbackTierAppend(t, g, it, e.Messages()...)
	if adjust != nil {
		adjust(&thing)
	}
	if got := putEvent(h.Service, sourceOf(g), it.Group.Thread, e, thing, byModel); got != it {
		t.Fatalf("putEvent returned %p, want the existing event %p", got, it)
	}
}

func fallbackTierKindCount(it *record.InboxItem, kind string) int {
	n := 0
	for _, entry := range it.Chain {
		if entry.Kind == kind {
			n++
		}
	}
	return n
}

// An ordinary fallback assignment in a group mention is not a direct-chat rewrite. Its appended thing's action rule
// raises an existing FYI event, preserves its words and triager, and records exactly one new triage decision.
func TestInboxGroupFallbackTierMentionAssignmentRaisesFYI(t *testing.T) {
	g := &groupLark{batch: groupBatch(), placed: map[string]bool{}, ruleTier: record.TierAction, fallback: connector.GroupFallbackResult{
		Assign: []connector.GroupAssign{{Message: "m1060", Event: "lark:F1:1051"}, {Message: "m1061", Event: "lark:F1:1051"}}}}
	h, _ := groupHub(t, g, nil)
	setGroupConversationKind(g, h, KindMention)
	it := h.Service.inbox.look().Items()["lark:F1:1051"]
	it.Tier, it.Reason = record.TierFYI, "Original reason"
	title, summary := it.Title, it.Summary

	h.collectInbox(context.Background(), roundPoll)
	h.waitGrouping()

	if len(g.fallbacks) != 1 {
		t.Fatalf("%d fallback calls, want 1", len(g.fallbacks))
	}
	if len(g.appends) != 1 || g.appends[0].Event != it.ID ||
		!slices.Equal(g.appends[0].Messages, []string{"m1060", "m1061"}) {
		t.Fatalf("appends %+v", g.appends)
	}
	if it.Title != title || it.Summary != summary || it.Tier != record.TierAction || it.Reason != source.ByRules(h.Service.inbox.UserLang()) ||
		it.TriagedBy != "model" || it.Urgent || it.Count != 3 || it.Last != "1061" || it.TriagedAt != "1051" || !it.Tiered() {
		t.Fatalf("mention assignment %+v", it)
	}
	if got := fallbackTierKindCount(it, record.ChainTriaged); got != 1 {
		t.Fatalf("%d triaged entries, want exactly 1; chain %v", got, chainKinds(it))
	}
	if len(h.Service.inbox.look().Items()) != 2 || h.Service.inbox.look().Items()["lark:F1:1060"] != nil {
		t.Fatalf("the ordinary assignment opened another event: %v", h.Service.inbox.look().Items())
	}
}

// Equal and lower rule tiers do not retriage an ordinary fallback target. Noise and an event with handled() true are
// not raised even by an action rule; all of their original triage fields survive and none gains a triaged entry.
func TestInboxGroupFallbackTierOrdinaryAppendNoRiseBranches(t *testing.T) {
	tests := []struct {
		name           string
		existing, rule string
		want           string
		urgent         bool
		handled        bool
	}{
		{name: "equal tier", existing: record.TierFYI, rule: record.TierFYI, want: record.TierFYI},
		{name: "higher existing tier", existing: record.TierAction, rule: record.TierFYI, want: record.TierAction, urgent: true},
		{name: "noise stays noise", existing: TierNoise, rule: record.TierAction, want: TierNoise},
		{name: "handled keeps every triage field", existing: record.TierFYI, rule: record.TierAction, want: record.TierFYI, urgent: true, handled: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := &groupLark{placed: map[string]bool{}, ruleTier: tc.rule}
			h, _ := groupHub(t, g, nil)
			it := h.Service.inbox.look().Items()["lark:F1:1051"]
			it.Title, it.Summary = "Original title", "Original summary"
			it.Tier, it.Reason, it.TriagedBy, it.Urgent = tc.existing, "Original reason", "model", tc.urgent
			if tc.handled {
				it.Handling = &InboxHandling{Owner: record.HandlingOwner, State: record.HandlingWaiting}
			}

			fallbackTierPutEvent(t, h, g, it, source.Plan(it.ID, "m1060", "m1061"), false, nil)

			if it.Title != "Original title" || it.Summary != "Original summary" || it.Tier != tc.want ||
				it.Reason != "Original reason" || it.TriagedBy != "model" || it.Urgent != tc.urgent ||
				it.Count != 3 || it.Last != "1061" {
				t.Fatalf("ordinary append %+v", it)
			}
			if got := fallbackTierKindCount(it, record.ChainTriaged); got != 0 {
				t.Fatalf("%d triaged entries without a rise; chain %v", got, chainKinds(it))
			}
		})
	}
}

// With no explicit eventRuleTier, an ordinary append uses the same EventTier default as fallback-new, which
// falls through to ruleTier(it): a mention without an actual @me is only FYI like a bot conversation (neither raises
// an existing FYI event), while a mention whose item does carry an @me still raises to action.
func TestInboxGroupFallbackTierUsesFallbackEventDefault(t *testing.T) {
	tests := []struct {
		name             string
		kind             string
		atMe             bool
		want             string
		wantByRules      bool
		wantTriagedCount int
	}{
		{name: "mention default without atMe", kind: KindMention, want: record.TierFYI},
		{name: "mention default with atMe", kind: KindMention, atMe: true, want: record.TierAction, wantByRules: true, wantTriagedCount: 1},
		{name: "bot default", kind: KindBot, want: record.TierFYI},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := &groupLark{placed: map[string]bool{}}
			h, _ := groupHub(t, g, nil)
			it := h.Service.inbox.look().Items()["lark:F1:1051"]
			it.Title, it.Summary = "Original title", "Original summary"
			it.Tier, it.Reason, it.TriagedBy = record.TierFYI, "Original reason", "model"

			fallbackTierPutEvent(t, h, g, it, source.Plan(it.ID, "m1060", "m1061"), false, func(thing *connector.InboxThing) {
				thing.Kind = tc.kind
				thing.Tier = ""
				thing.Extra.RuleTier = ""
				// The item's Lark block is set from the thing's own extra (fillMigrated/setBlocks), not left over
				// from before the append: an @me has to travel with the thing to reach ruleTier.
				thing.Extra.Lark = rawJSON(InboxLark{AccountID: 1, FeedID: "F1", AtMe: tc.atMe})
			})

			wantReason := "Original reason"
			if tc.wantByRules {
				wantReason = source.ByRules(h.Service.inbox.UserLang())
			}
			if it.Title != "Original title" || it.Summary != "Original summary" || it.Tier != tc.want ||
				it.Reason != wantReason || it.TriagedBy != "model" {
				t.Fatalf("default-tier append %+v", it)
			}
			if got := fallbackTierKindCount(it, record.ChainTriaged); got != tc.wantTriagedCount {
				t.Fatalf("%d triaged entries, want %d; chain %v", got, tc.wantTriagedCount, chainKinds(it))
			}
		})
	}
}

// The existing direct-chat fallback-new rewrite remains monotonic. Only its actual rise contributes a triaged entry;
// equal, lower and noise cases preserve the original reason and contribute none.
func TestInboxGroupFallbackTierDMJoinChainIsMonotonic(t *testing.T) {
	tests := []struct {
		name             string
		existing, rule   string
		want             string
		urgent           bool
		wantByRules      bool
		wantTriagedCount int
	}{
		{name: "rise", existing: record.TierFYI, rule: record.TierAction, want: record.TierAction, wantByRules: true, wantTriagedCount: 1},
		{name: "equal", existing: record.TierFYI, rule: record.TierFYI, want: record.TierFYI},
		{name: "lower", existing: record.TierAction, rule: record.TierFYI, want: record.TierAction, urgent: true},
		{name: "noise", existing: TierNoise, rule: record.TierAction, want: TierNoise},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g, h, it, _ := groupDMJoinFixture(t, connector.GroupFallbackResult{
				New: []connector.GroupNew{{Key: "k1", Messages: []string{"m1060", "m1061"}, RuleTier: connector.Tier(tc.rule)}},
			})
			it.Tier, it.Reason, it.Urgent = tc.existing, "Original reason", tc.urgent
			title, summary := it.Title, it.Summary

			h.collectInbox(context.Background(), roundPoll)
			h.waitGrouping()

			if len(g.appends) != 1 || g.appends[0].Event != it.ID {
				t.Fatalf("appends %+v", g.appends)
			}
			wantReason := "Original reason"
			if tc.wantByRules {
				wantReason = source.ByRules(h.Service.inbox.UserLang())
			}
			if it.Title != title || it.Summary != summary || it.Tier != tc.want || it.Reason != wantReason ||
				it.TriagedBy != "model" || it.Urgent != tc.urgent || it.Count != 3 || it.Last != "1061" {
				t.Fatalf("direct-chat join %+v", it)
			}
			if got := fallbackTierKindCount(it, record.ChainTriaged); got != tc.wantTriagedCount {
				t.Fatalf("%d triaged entries, want %d; chain %v", got, tc.wantTriagedCount, chainKinds(it))
			}
			if len(h.Service.inbox.look().Items()) != 2 || h.Service.inbox.look().Items()["lark:F1:1060"] != nil {
				t.Fatalf("the rewrite opened another event: %v", h.Service.inbox.look().Items())
			}
		})
	}
}

// A model closeout keeps a done event's own triage even when the appended thing carries an action rule. The new
// ordinary-fallback floor must not leak into this keepDone path.
func TestInboxGroupFallbackTierModelCloseoutHasNoFloor(t *testing.T) {
	g := &groupLark{placed: map[string]bool{}, ruleTier: record.TierAction}
	h, _ := groupHub(t, g, nil)
	it := h.Service.inbox.look().Items()["lark:F1:900"]
	it.Count, it.Read = 1, true
	it.Title, it.Summary = "Original closeout title", "Original closeout summary"
	it.Tier, it.Reason, it.TriagedBy, it.Urgent = record.TierFYI, "Original closeout reason", "model", false
	doneAt := *it.DoneAt
	closeout := false

	fallbackTierPutEvent(t, h, g, it, source.Plan(it.ID, "m1060", "m1061").Worded("Model closeout title", "Model closeout summary", "Model closeout reason").Ranked(record.TierAction, "", true).Reopening(&closeout), true, nil)

	if it.DoneAt == nil || !it.DoneAt.Equal(doneAt) || it.DoneBy != "user" || !it.Read ||
		it.Title != "Original closeout title" || it.Summary != "Original closeout summary" ||
		it.Tier != record.TierFYI || it.Reason != "Original closeout reason" || it.TriagedBy != "model" || it.Urgent ||
		it.Count != 3 || it.Last != "1061" {
		t.Fatalf("model closeout %+v", it)
	}
	if got := fallbackTierKindCount(it, record.ChainTriaged); got != 0 {
		t.Fatalf("the closeout gained %d triaged entries; chain %v", got, chainKinds(it))
	}
	if got := fallbackTierKindCount(it, ChainReopened); got != 0 {
		t.Fatalf("the closeout gained %d reopened entries; chain %v", got, chainKinds(it))
	}
}

// A mute keeping a direct-chat rewrite done does not disable the rewrite's pre-existing A-8 floor. This is distinct
// from a model closeout: the event stays done and read, while its rise is recorded once and it is not reopened.
func TestInboxGroupFallbackTierMutedDMJoinKeepsA8Floor(t *testing.T) {
	g := &groupLark{batch: groupBatch(), placed: map[string]bool{}, ruleTier: record.TierAction}
	h, _ := groupHub(t, g, nil)
	setGroupConversationKind(g, h, KindDM)
	it := h.Service.inbox.look().Items()["lark:F1:900"]
	it.Count, it.Read = 1, true
	it.Title, it.Summary = "Original muted title", "Original muted summary"
	it.Tier, it.Reason, it.TriagedBy = record.TierFYI, "Original muted reason", "model"
	doneAt := *it.DoneAt
	h.Service.inbox.look().SetMutes([]ledger.InboxMute{{ID: "m1", Source: "lark", Tag: connector.TagChat, Value: "F1", Name: "Example conversation"}})

	it.UpdatedAt = time.Now()
	h.Service.writeGroup(context.Background(), sourceOf(g), *g.batch, source.RulePlan([]string{it.ID}, source.Plan("", "m1060", "m1061").Ranked(record.TierAction, "", false)))

	if it.DoneAt == nil || !it.DoneAt.Equal(doneAt) || it.DoneBy != "user" || !it.Read ||
		it.Title != "Original muted title" || it.Summary != "Original muted summary" ||
		it.Tier != record.TierAction || it.Reason != source.ByRules(h.Service.inbox.UserLang()) || it.TriagedBy != "model" ||
		it.Count != 3 || it.Last != "1061" {
		t.Fatalf("muted direct-chat join %+v", it)
	}
	if got := fallbackTierKindCount(it, record.ChainTriaged); got != 1 {
		t.Fatalf("%d triaged entries, want exactly 1; chain %v", got, chainKinds(it))
	}
	if got := fallbackTierKindCount(it, ChainReopened); got != 0 {
		t.Fatalf("the muted event gained %d reopened entries; chain %v", got, chainKinds(it))
	}
}

func fallbackTierAppend(t *testing.T, g *groupLark, it *record.InboxItem, messages ...string) connector.InboxThing {
	t.Helper()
	thing, err := g.GroupAppend(context.Background(), connector.GroupAppend{
		Thread: it.Group.Thread, Event: it.ID, Meta: it.Meta, Messages: messages,
	})
	if err != nil {
		t.Fatal(err)
	}
	return thing
}

// Reopening a done event does not stop handled() from being true. Its processing conversation still owns triage,
// so an ordinary fallback append must not use the reopen branch to bypass the handled-event guard.
func TestInboxGroupFallbackTierDoneHandledReopenKeepsTriage(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark func(*record.InboxItem)
	}{
		{name: "handling", mark: func(it *record.InboxItem) {
			it.Handling = &InboxHandling{Owner: record.HandlingOwner, State: record.HandlingWaiting}
		}},
		{name: "suggestion", mark: func(it *record.InboxItem) {
			it.Suggestion = &record.InboxSuggestion{Version: 1, Kind: record.SuggestReply, Text: "Original suggestion"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &groupLark{placed: map[string]bool{}, ruleTier: record.TierAction}
			h, _ := groupHub(t, g, nil)
			it := h.Service.inbox.look().Items()["lark:F1:900"]
			it.Count, it.Read = 1, true
			it.Title, it.Summary = "Original title", "Original summary"
			it.Tier, it.Reason, it.TriagedBy, it.Urgent = record.TierFYI, "Original reason", "model", false
			tc.mark(it)
			if !it.Handled() {
				t.Fatal("the fixture must satisfy handled()")
			}

			fallbackTierPutEvent(t, h, g, it, source.Plan(it.ID, "m1060", "m1061"), false, nil)

			if !it.Open() || it.DoneBy != "" || it.Read || !it.Handled() {
				t.Fatalf("the fallback assignment did not follow the ordinary reopen path: %+v", it)
			}
			if it.Title != "Original title" || it.Summary != "Original summary" || it.Tier != record.TierFYI ||
				it.Reason != "Original reason" || it.TriagedBy != "model" || it.Urgent ||
				it.Count != 3 || it.Last != "1061" {
				t.Fatalf("a handled event was retriaged while reopening: %+v", it)
			}
			if got := fallbackTierKindCount(it, record.ChainTriaged); got != 0 {
				t.Fatalf("a handled event gained %d triaged entries; chain %v", got, chainKinds(it))
			}
		})
	}
}

// A direct assignment and a fallback-new rewrite can share the rewritten append. The rewrite keeps its own noise
// floor, but that must not hide the ordinary assignment's action rule from the returned thing: the event takes the
// highest floor contributed by either kind of fallback assignment.
func TestInboxGroupFallbackTierMixedDMAndOrdinaryFloors(t *testing.T) {
	g, h, it, _ := groupDMJoinFixture(t, connector.GroupFallbackResult{
		Assign: []connector.GroupAssign{{Message: "m1060", Event: "lark:F1:1051"}},
		New:    []connector.GroupNew{{Key: "k1", Messages: []string{"m1061"}, RuleTier: connector.TierNoise}},
	})
	g.ruleTier = record.TierAction
	it.Tier, it.Reason, it.TriagedBy = record.TierFYI, "Original reason", "model"
	title, summary := it.Title, it.Summary

	h.collectInbox(context.Background(), roundPoll)
	h.waitGrouping()

	if len(g.appends) != 1 || g.appends[0].Event != it.ID ||
		!slices.Equal(g.appends[0].Messages, []string{"m1060", "m1061"}) {
		t.Fatalf("appends %+v", g.appends)
	}
	if it.Title != title || it.Summary != summary || it.Tier != record.TierAction || it.Reason != source.ByRules(h.Service.inbox.UserLang()) ||
		it.TriagedBy != "model" || it.Count != 3 || it.Last != "1061" {
		t.Fatalf("the ordinary assignment's higher floor was lost in the mixed append: %+v", it)
	}
	if got := fallbackTierKindCount(it, record.ChainTriaged); got != 1 {
		t.Fatalf("%d triaged entries, want exactly 1; chain %v", got, chainKinds(it))
	}
}

// A handling conclusion can move action to FYI with a concluded entry but no FYI triage entry. When a later fallback
// append raises FYI to action, the older action triage text must not deduplicate this new decision out of the chain.
func TestInboxGroupFallbackTierRiseAfterEarlierActionTriageAddsEntry(t *testing.T) {
	g := &groupLark{placed: map[string]bool{}, ruleTier: record.TierAction}
	h, _ := groupHub(t, g, nil)
	it := h.Service.inbox.look().Items()["lark:F1:1051"]
	it.Tier, it.Reason = record.TierAction, "Original action reason"
	it.Chain = []record.InboxChainEntry{{ID: "c1", Kind: record.ChainReceived, Text: "Received"}}
	it.ChainSeq = 1
	h.Service.inbox.NoteTierLocked(it)
	it.Tier, it.Reason = record.TierFYI, "Conversation moved this to FYI"
	it.Chain = append(it.Chain, record.InboxChainEntry{Kind: record.ChainConcluded, Text: "Concluded"})
	before := fallbackTierKindCount(it, record.ChainTriaged)
	if before != 1 {
		t.Fatalf("fixture has %d earlier triaged entries, want 1", before)
	}
	fallbackTierPutEvent(t, h, g, it, source.Plan(it.ID, "m1060", "m1061"), false, nil)
	if it.Tier != record.TierAction || it.Reason != source.ByRules(h.Service.inbox.UserLang()) {
		t.Fatalf("the fallback append did not rise: %+v", it)
	}
	if got := fallbackTierKindCount(it, record.ChainTriaged); got != before+1 {
		t.Fatalf("the actual rise added %d triaged entries, want 1; chain %v", got-before, chainKinds(it))
	}
}

// A repeated append response is not another triage decision: the first delivery rises once, and the same version
// changes neither the count nor the chain when delivered again.
func TestInboxGroupFallbackTierRepeatedRiseIsIdempotent(t *testing.T) {
	g := &groupLark{placed: map[string]bool{}, ruleTier: record.TierAction}
	h, _ := groupHub(t, g, nil)
	it := h.Service.inbox.look().Items()["lark:F1:1051"]
	it.Tier, it.Reason, it.TriagedBy = record.TierFYI, "Original reason", "model"
	thing := fallbackTierAppend(t, g, it, "m1060", "m1061")
	planned := source.Plan(it.ID, "m1060", "m1061")

	if got := putEvent(h.Service, sourceOf(g), it.Group.Thread, planned, thing, false); got != it {
		t.Fatalf("first putEvent returned %p, want %p", got, it)
	}
	chain := append([]record.InboxChainEntry(nil), it.Chain...)
	if it.Tier != record.TierAction || fallbackTierKindCount(it, record.ChainTriaged) != 1 || it.Count != 3 {
		t.Fatalf("first delivery %+v; chain %v", it, chainKinds(it))
	}
	if got := putEvent(h.Service, sourceOf(g), it.Group.Thread, planned, thing, false); got != nil {
		t.Fatalf("repeated putEvent returned %p, want nil", got)
	}
	if it.Count != 3 || it.Last != "1061" || !slices.Equal(chainKinds(it), chainKinds(&record.InboxItem{Chain: chain})) {
		t.Fatalf("repeated delivery changed the event: %+v", it)
	}
}

// Ordinary fallback assignments use the same done-preserving mute path as direct-chat rewrites. An actual rise is
// recorded once even though the event stays done and read; no reopened entry is added.
func TestInboxGroupFallbackTierOrdinaryMutedDoneRise(t *testing.T) {
	g := &groupLark{placed: map[string]bool{}, ruleTier: record.TierAction}
	h, _ := groupHub(t, g, nil)
	it := h.Service.inbox.look().Items()["lark:F1:900"]
	it.Count, it.Read = 1, true
	it.Title, it.Summary = "Original title", "Original summary"
	it.Tier, it.Reason, it.TriagedBy = record.TierFYI, "Original reason", "model"
	doneAt := *it.DoneAt
	h.Service.inbox.look().SetMutes([]ledger.InboxMute{{ID: "m1", Source: "lark", Tag: connector.TagChat, Value: "F1", Name: "Example conversation"}})
	fallbackTierPutEvent(t, h, g, it, source.Plan(it.ID, "m1060", "m1061"), false, nil)
	if it.DoneAt == nil || !it.DoneAt.Equal(doneAt) || it.DoneBy != "user" || !it.Read ||
		it.Title != "Original title" || it.Summary != "Original summary" || it.Tier != record.TierAction ||
		it.Reason != source.ByRules(h.Service.inbox.UserLang()) || it.TriagedBy != "model" || it.Count != 3 || it.Last != "1061" {
		t.Fatalf("muted ordinary append %+v", it)
	}
	if got := fallbackTierKindCount(it, record.ChainTriaged); got != 1 {
		t.Fatalf("%d triaged entries, want exactly 1; chain %v", got, chainKinds(it))
	}
	if got := fallbackTierKindCount(it, ChainReopened); got != 0 {
		t.Fatalf("the muted event gained %d reopened entries; chain %v", got, chainKinds(it))
	}
}

// Fallback rises must bypass noteTriaged's same-text dedup, but model-driven reopens retain their existing chain
// semantics. In particular, a model reopen that returns to the tier of the latest triaged entry does not add a duplicate.
func TestInboxGroupFallbackTierModelReopenKeepsTriageDedup(t *testing.T) {
	g := &groupLark{placed: map[string]bool{}, ruleTier: record.TierFYI}
	h, _ := groupHub(t, g, nil)
	it := h.Service.inbox.look().Items()["lark:F1:900"]
	it.Count, it.Read = 1, true
	it.Tier, it.Reason = record.TierAction, "Earlier model action"
	it.Chain = []record.InboxChainEntry{{ID: "c1", Kind: record.ChainReceived, Text: "Received"}}
	it.ChainSeq = 1
	h.Service.inbox.NoteTierLocked(it)
	it.Tier, it.Reason = record.TierFYI, "Conversation moved this to FYI"
	it.Chain = append(it.Chain, record.InboxChainEntry{Kind: record.ChainConcluded, Text: "Concluded"})
	before := fallbackTierKindCount(it, record.ChainTriaged)
	if before != 1 {
		t.Fatalf("fixture has %d earlier triaged entries, want 1", before)
	}

	fallbackTierPutEvent(t, h, g, it, source.Plan(it.ID, "m1060", "m1061").Worded("Model reopen title", "Model reopen summary", "Model reopen reason").Ranked(record.TierAction, "", false), true, nil)

	if !it.Open() || it.Tier != record.TierAction || it.Reason != "Model reopen reason" || it.TriagedBy != "model" {
		t.Fatalf("model reopen did not apply its triage: %+v", it)
	}
	if got := fallbackTierKindCount(it, record.ChainTriaged); got != before {
		t.Fatalf("model reopen added %d duplicate triaged entries; chain %v", got-before, chainKinds(it))
	}
}

// The broadened handled-reopen guard must not change legacy triager provenance. Before it routed fallback reopens
// through the handled branch, this path restored an empty triaged_by from old data instead of backfilling "model".
func TestInboxGroupFallbackTierDoneHandledReopenKeepsEmptyTriager(t *testing.T) {
	g := &groupLark{placed: map[string]bool{}, ruleTier: record.TierAction}
	h, _ := groupHub(t, g, nil)
	it := h.Service.inbox.look().Items()["lark:F1:900"]
	it.Count, it.Read = 1, true
	it.Tier, it.Reason, it.TriagedBy = record.TierFYI, "Original reason", ""
	it.Handling = &InboxHandling{Owner: record.HandlingOwner, State: record.HandlingWaiting}
	fallbackTierPutEvent(t, h, g, it, source.Plan(it.ID, "m1060", "m1061"), false, nil)
	if !it.Open() || !it.Handled() || it.Tier != record.TierFYI || it.Reason != "Original reason" {
		t.Fatalf("handled fallback reopen did not preserve triage: %+v", it)
	}
	if it.TriagedBy != "" {
		t.Fatalf("legacy empty triaged_by became %q during fallback reopen", it.TriagedBy)
	}
}
