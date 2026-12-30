package assist

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Sorter gives the items their tiers. What it keeps itself is guarded by the ledger's hold: it is read and changed in a
// step only.
type Sorter struct {
	book *ledger.Book
	desk *source.Desk
	pace *triagepace.Book
	// again: the stale "Needs you" items sorted again this run, tried once each. held: by source, the new items its last
	// collection held back. Memory only.
	again map[string]bool
	held  map[string]Held
}

func NewSorter(book *ledger.Book, desk *source.Desk, pace *triagepace.Book) *Sorter {
	return &Sorter{book: book, desk: desk, pace: pace, again: map[string]bool{}}
}

// Criteria is what a pass goes by: the user's names, how long an item sorted before waits, and whether the user wrote
// rules of their own.
type Criteria struct {
	owner    []string
	cooldown time.Duration
	rules    bool
}

func refsOf(b *ledger.Step, items []*record.InboxItem) []ledger.Ref {
	out := make([]ledger.Ref, len(items))
	for i, it := range items {
		out[i] = b.Ref(it)
	}
	return out
}

func NewCriteria(owner []string, cooldown time.Duration, rules bool) Criteria {
	return Criteria{owner: owner, cooldown: cooldown, rules: rules}
}

// Due are the open items the model is to be asked about now: those whose content changed since they were last looked at,
// a few whose rule tier only stands in, and a few sorted under older criteria. kept are the writes of those that keep
// their grade by rule, which the caller saves. When and whether an item sorted before is asked again is triagepace's.
func (s *Sorter) Due(c Criteria, now time.Time) (todo []ledger.Ref, kept []*ledger.Write) {
	s.book.Step(func(b *ledger.Step) {
		var stale, ruled, ask []*record.InboxItem
		b.Kept(func(it *record.InboxItem) {
			if it.VisibilityExcluded || it.ExternallyRouted() {
				return
			}
			if !it.Open() || it.TriagedAt == it.Last || it.Context == "" {
				if s.stale(b, it, false) {
					stale = append(stale, it)
				}
				return
			}
			if it.HandlesNewMessages() { // its processing conversation decides
				it.TriagedAt, it.RuleOf, it.GroupSummaryPending = it.Last, "", false
				return
			}
			if it.RuleOf == it.Last { // provisional rule tier: retried below, a few at a time
				if it.RuleTierProvisional() {
					ruled = append(ruled, it)
				}
				return
			}
			q := b.Policy(it) // a policy of the owner's has the last word: the model sorts a tier it would change, and at once Needs you
			p := q
			if p != nil && (p.Tier == "" || !it.PolicyTierApplies()) {
				p = nil
			}
			move := triagepace.NewMove(it.Kind, it.Preview, it.Context, it.Last, it.TriagedAt).Lark(it.Lark).MailDirect(it.Mail != nil && it.Mail.Direct).
				Graded(it.Tier, c.rules || strings.TrimSpace(it.Rules) != "" || p != nil && p.Tier != it.Tier || b.PolicyTwin(it) == ledger.TwinFirst).
				Policy(p != nil && p.Tier == record.TierAction)
			asked := move.Rule(s.desk.RuleTier(it), it.Connector != nil && it.Connector.RuleTier == "").Pending(it.RuleOf != "")
			if step := s.pace.Triage(it.ID, asked, c.owner, c.cooldown, now); step.Keeps() {
				w := ledger.BeginWrite(it) // a group's FYI or noise: the grade stands by rule, saved as a sort is, with no model
				it.TriagedAt, it.RuleOf = it.Last, ""
				b.Settle(w)
				w.WhenSaved(s.pace.Keep(it.ID, move)) // the pacing counts it then
				kept = append(kept, w)
			} else if step.Asks() { // else it waits out its cooldown: a pass after that asks
				ask = append(ask, it)
			}
		})
		ask = append(ask, triagepace.RuledDue(s.pace, ruled, now, func(it *record.InboxItem) time.Time { return it.UpdatedAt })...)
		// The oldest criteria's items go first, the newest activity first among them; each is tried once a run.
		slices.SortFunc(stale, func(x, y *record.InboxItem) int { return y.UpdatedAt.Compare(x.UpdatedAt) })
		for _, it := range stale[:min(len(stale), triagepace.PerPass)] {
			s.again[it.ID] = true
			ask = append(ask, it)
		}
		todo = refsOf(b, ask)
	})
	return todo, kept
}

// stale: an open "Needs you" item whose tier was given under older criteria (record.TierRev), not yet sorted again this
// run (asked: it is being, so that is not checked). Only Lark and mail items and connectors' events (a connector's other
// items carry its rules' tier). Left out: anything the AI twin or a follow-up touched (handling, a suggestion, a due
// check, its agent record: their Needs you is theirs), a tier a policy sets (it would set it again), and items without
// text.
func (s *Sorter) stale(b *ledger.Step, it *record.InboxItem, asked bool) bool {
	p := b.Policy(it)
	return inboxcontext.ShouldRetriageStale(it.Open(), it.Tier, it.TriageRev, record.TierRev, it.Context, it.TriagedAt, it.Last,
		it.Handled(), record.CurrentSuggestion(it) != nil, it.Handling != nil, it.Follow != nil, it.Agent != nil,
		!asked && s.again[it.ID], it.Connector != nil, it.Group != nil, p != nil && p.Tier != "")
}

// Unsorted is the item of a recovered activity while it still waits for its tier; nil otherwise.
func (s *Sorter) Unsorted(m source.Move) (out ledger.Ref) {
	s.book.Step(func(b *ledger.Step) {
		if it := b.Item(m.ID()); it != nil && it.Last == m.Last() && it.Open() && !it.HandlesNewMessages() && it.TriagedAt != it.Last && it.Context != "" {
			out = b.Ref(it)
		}
	})
	return out
}

// Ready reports whether a recovered activity may be worked on. A legacy queued record also needs a saved model or rule
// tier before the start pass can take it.
func (s *Sorter) Ready(m source.Move) (ready bool) {
	s.book.Step(func(b *ledger.Step) {
		it := b.Item(m.ID())
		ready = it != nil && it.Last == m.Last() && it.Open() && (it.HandlesNewMessages() || it.Tiered())
	})
	return ready
}

// Sort gives it what the model answered about last; when the model failed the item gets its fallback tier (and no
// summary). When its connection is held the item stays unsorted. An item without a fallback (a connector's thing its
// rules leave to the model) keeps what it shows until a pass gets an answer. It returns the change, settled, which the
// caller saves; nil when the item was left as it was.
func (s *Sorter) Sort(r ledger.Ref, last string, v Verdict, started time.Time) (out *ledger.Write) {
	s.book.Step(func(b *ledger.Step) {
		if it := b.Of(r); it != nil {
			out = s.sort(b, it, last, v, started)
		}
	})
	return out
}

func (s *Sorter) sort(b *ledger.Step, it *record.InboxItem, last string, v Verdict, started time.Time) *ledger.Write {
	if it.Last != last || it.HandlesNewMessages() || it.ExternallyRouted() { // the item moved on while the model answered
		return nil
	}
	ruled := it.RuleOf == last
	if v.state == "" {
		s.pace.RuledAnswered()
	}
	if ruled && (v.state != "" || !it.RuleTierProvisional()) {
		return nil // still no answer (it keeps its rule tier, a later pass asks again), or the item moved on meanwhile
	}
	if it.TriagedAt == last { // sorted again under new criteria (stale)
		if v.state == Paused || v.state == Unconfigured || v.state == Timeout {
			delete(s.again, it.ID) // the model wasn't there: a later pass tries again
			return nil
		}
		if !s.stale(b, it, true) { // filed, handled or sorted again meanwhile
			return nil
		}
	}
	w := ledger.BeginWrite(it)
	settled := func() *ledger.Write { b.Settle(w); return w }
	fallback := s.desk.RuleTier(it)
	switch {
	case v.state == Paused:
		// The model's connection is held (quota used up, busy): not sorted, so a pass after it is back asks again.
		// Meanwhile an unsorted item sits in its rule tier rather than in "Needs you".
		if it.Tier == "" && fallback != "" {
			it.Tier, it.Reason, it.TriageRev, it.ResponseTier = fallback, source.ByRules(b.UserLang()), record.TierRev, ""
			b.ApplyPolicy(it)
			return settled()
		}
		return nil
	case v.state == "":
		w.WhenSaved(s.pace.Sort(it.ID, v.seen)) // the cooldown counts from then, and what the model was shown is seen
		if !it.KeepsWords() && (it.TitleBy != record.TitleByAssistant || it.TriagedAt != last) {
			it.Summary = v.summary
		}
		if ruled && it.GroupSummaryPending { // the append already applied the rule floor and user policy
			it.TriagedAt, it.TriageRev = last, record.TierRev
			it.RuleOf, it.GroupSummaryPending = "", false
			return settled()
		}
		it.Tier, it.Reason = v.tier, v.reason
		it.Urgent = v.urgent && v.tier == record.TierAction
		it.ResponseTier = responseTier(it, v)
		if it.Group != nil { // an event sorted again: its tier is the model's now, not its connector's rule
			it.TriagedBy = "model"
		}
	case fallback == "" || it.TriagedAt == last:
		// No fallback, or sorted before (stale): what it shows stays.
		return nil
	default:
		it.Tier, it.Reason, it.ResponseTier = fallback, source.ByRules(b.UserLang()), ""
	}
	b.ApplyPolicy(it) // the user's policy has the last word on the tier
	b.LiftMerged(it)  // a merged row stays at its rows' highest tier (#7230)
	it.TriageRev, it.RuleOf, it.GroupSummaryPending = record.TierRev, "", false
	s.tiered(it, last, v)
	it.Timing().Triaged(last, started)
	b.NoteTier(it)
	// Sorting can settle an item read elsewhere while it was still unsorted (not one filed while the model thought).
	if it.Read && it.Tier != record.TierAction && it.Open() && record.CurrentSuggestion(it) == nil {
		b.File(it, time.Now(), "read")
	}
	return settled()
}

// tiered marks what the item says as sorted. When the model was asked and did not answer, the rule tier only stands in
// until it does. Not "no model" (nothing to wait for), and not a held connection. The rule-tiered items are not asked
// again right after a failure: new items asking it in the meantime find out first whether it is back.
func (s *Sorter) tiered(it *record.InboxItem, last string, v Verdict) {
	if v.state == Failed || v.state == Timeout {
		it.RuleOf = last
		s.pace.DeferRuled(triagepace.Now())
		return
	}
	it.TriagedAt = last
}

func responseTier(it *record.InboxItem, v Verdict) assistantwire.InboxResponseTier {
	return inboxautoagent.ResolveTriageResponseTier(it.Tier, string(v.response), it.Title, it.Summary, it.Preview, it.Context, it.Doc != nil, it.Mail != nil, it.Moment != nil)
}
