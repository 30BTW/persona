package assist

import (
	"fmt"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Held is a source's new items its last collection held back: not sorted, so not in the inbox yet.
type Held struct {
	name    string
	waiting int
	state   string // why, the most telling of theirs
	reason  string // the same for people
	err     error
}

func NewHeld(waiting int, state, reason string) Held {
	return Held{waiting: waiting, state: state, reason: reason}
}

func (h Held) Name() string   { return h.name }
func (h Held) Waiting() int   { return h.waiting }
func (h Held) State() string  { return h.state }
func (h Held) Reason() string { return h.reason }

func (h Held) shows(o Held) bool {
	return h.name == o.name && h.waiting == o.waiting && h.state == o.state && h.reason == o.reason
}

// Held are the new items held back, by source.
func (s *Sorter) Held() (out map[string]Held) {
	s.book.Step(func(*ledger.Step) { out = maps.Clone(s.held) })
	return out
}

// HoldBack keeps a round's held-back counts: the sources it read get theirs (none: nothing waits); the others keep their
// last ones while the hub still has them. changed says whether the status the apps see did, and news is a line for the
// log about each source's first hold or new reason.
func (s *Sorter) HoldBack(round *ledger.Round, held map[string]Held) (changed bool, news []string) {
	s.book.Step(func(*ledger.Step) { changed, news = s.holdBack(round, held) })
	return changed, news
}

func (s *Sorter) holdBack(round *ledger.Round, held map[string]Held) (changed bool, news []string) {
	next := map[string]Held{}
	for src, x := range s.held {
		if _, again := round.ReadSource(src); !again && round.KnowsSource(src) {
			next[src] = x
		}
	}
	for src, x := range held {
		x.name, _ = round.ReadSource(src)
		if prev, ok := s.held[src]; !ok || prev.state != x.state {
			why := x.reason
			if x.err != nil {
				why += ": " + x.err.Error()
			}
			news = append(news, fmt.Sprintf("inbox: %s: %d new item(s) held back, not triaged (%s)", src, x.waiting, why))
		}
		next[src] = x
	}
	changed = len(next) != len(s.held)
	for src, x := range next {
		prev, ok := s.held[src]
		changed = changed || !ok || !prev.shows(x)
	}
	s.held = next
	return changed, news
}

// Admission is what a round's new items came to.
type Admission struct {
	in              []*ledger.Write
	changed, behind bool
	news            []string
}

// Writes are those of the items let in, which the caller saves; one that cannot be written is forgotten again (#4981):
// its connector hands it in again.
func (a Admission) Writes() []*ledger.Write { return a.in }

// HeldChanged reports whether the status of the held-back items the apps see changed.
func (a Admission) HeldChanged() bool { return a.changed }

// Behind reports whether there were more items than the round sorted.
func (a Admission) Behind() bool { return a.behind }

// News are lines for the log.
func (a Admission) News() []string { return a.news }

// Admit lets in the new items of a round that got a tier: the model's, or — when the model can't (switched off, not set
// up, held, failing, too slow) — inboxcontext.AdmitTier with "By rule". One the model failed on (an error, too slow) is
// asked again once it answers (#8298); else the rule tier is final. The rest are dropped this round and counted as held
// back. verdicts are todo's, one each.
func (s *Sorter) Admit(round *ledger.Round, todo []ledger.Ref, verdicts []Verdict, states source.EntityStates) (a Admission) {
	s.book.Step(func(b *ledger.Step) {
		held := map[string]Held{}
		for i, r := range todo {
			it := b.Of(r)
			if it == nil {
				continue
			}
			if cur := b.Item(r.ID()); cur != nil && cur != it { // a newer round already kept this id: its result wins (#43790)
				continue
			}
			v := verdicts[i]
			fallback := inboxcontext.AdmitTier(s.desk.RuleTier(it), v.off)
			switch {
			case v.state == Excluded:
				// An older source can hand in an excluded item before the source-side veto is installed. Keep it visible to
				// the owner, but admit it unsorted and persist the same retroactive boundary as an existing item.
				it.VisibilityExcluded = true
				it.Tier, it.Reason, it.ResponseTier = record.TierAction, i18n.T(b.UserLang(), "assistant-inbox_agent.never"), ""
			case v.state == "":
				it.Tier, it.Summary, it.Reason = v.tier, v.summary, v.reason
				it.ResponseTier = responseTier(it, v)
				s.pace.RuledAnswered()
			case v.state != Behind && fallback != "":
				it.Tier, it.Reason, it.ResponseTier = fallback, source.ByRules(b.UserLang()), ""
			default:
				s.pace.Held(it.ID, v.state, v.why, v.asked, triagepace.Now()) // a held one was no call: it counts nothing
				src := round.WaitsFrom(it.ID)
				x := held[src]
				x.waiting++
				if MoreTelling(v.state, x.state) {
					x.state, x.reason, x.err = v.state, v.why, v.err
				}
				held[src] = x
				a.behind = a.behind || v.state == Behind
				continue
			}
			it.Urgent = v.state == "" && v.urgent && it.Tier == record.TierAction
			if v.state != Excluded {
				b.ApplyPolicy(it)
			}
			it.TriageRev = record.TierRev
			s.tiered(it, it.Last, v)
			b.NoteTier(it)
			b.Publish(it)
			w := ledger.NewWrite(it)
			b.Settle(w)
			w.WhenSaved(s.pace.Admitted(it.ID, v.seen, v.state == ""))
			a.in = append(a.in, w)
		}
		a.in = s.desk.At(b).EndEntitiesAdmitted(a.in, states, time.Now())
		a.changed, a.news = s.holdBack(round, held)
	})
	return a
}
