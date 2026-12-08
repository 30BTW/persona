package kbhistory

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/historyconsent"
	"github.com/nwverse/persona/server/internal/kb/historyconsent/historyconsentadapt"
)

// This file is the history driver's bridge to the consent domain slice (internal/kb/historyconsent) and its adapter
// (internal/kb/historyconsent/historyconsentadapt). The consent rules — the plan entity, approve/revoke/widen, the
// read-need comparison and the STOP record — have one definition in the slice; the driver keeps only its run, paging,
// pacing, anchors and logs, and reads/writes the plan and STOP files through the adapter's Record and plain views.

// Unlisted is the synthetic kind of a chat the plan did not list but the source's search found the owner's messages
// in (often one the account left). The selection judges it as a group.
const Unlisted = "unlisted"

// Plan is the driver's working plan: the adapter's stored record, the same JSON shape the import wrote before K2.
// Decisions go through the core entity via the helpers below; the record is what the listing and progress read.
type Plan = historyconsentadapt.Record

// Stop is the driver's view of the STOP record: the file's time and the reason vocabulary the logs, status and
// i18n reason lines use. The adapter owns the file JSON and the lenient hand-written reading; the wrappers map the
// plain contract view to this type.
type Stop struct {
	At time.Time
	historyReason
	By     string // "tool" (kb_history_stop), "driver" (the import stopped itself); empty for a hand-made STOP
	Source string
}

// ReadStop reads STOP through the consent adapter; the bool says the file is present (an unreadable or plain-text
// STOP counts as present and reads as stop_file).
func ReadStop(data string) (Stop, bool) {
	view, err := historyconsentadapt.ReadStop(data)
	if err != nil || view.IsNone() {
		return Stop{}, false
	}
	var s assistantwire.KBHistoryStop
	view.Match(func(v assistantwire.KBHistoryStop) { s = v }, func() {})
	return Stop{
		At:            s.At,
		historyReason: historyReason{Code: s.Code, Args: s.Args, Text: s.Text},
		By:            s.By,
		Source:        s.Source,
	}, true
}

// WriteStop writes the driver's STOP view through the adapter in the pre-K2 JSON shape.
func WriteStop(data string, st Stop) error {
	return historyconsentadapt.WriteStop(data, assistantwire.KBHistoryStop{
		At:     st.At,
		Code:   st.Code,
		Args:   st.Args,
		Text:   st.Text,
		By:     st.By,
		Source: st.Source,
	})
}

// RemoveStop removes STOP (resume); absence is not an error.
func RemoveStop(data string) error { return historyconsentadapt.RemoveStop(data) }

// LoadPlan reads a source's plan record; false when there is no plan file.
func LoadPlan(data, source string) (*Plan, bool, error) {
	rec, ok, err := loadPlanRecord(data, source)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, nil
	}
	return &rec, true, nil
}

func loadPlanRecord(data, source string) (Plan, bool, error) {
	opt, err := historyconsentadapt.LoadRecord(data, source)
	if err != nil {
		return Plan{}, false, err
	}
	if opt.IsNone() {
		return Plan{}, false, nil
	}
	var rec Plan
	opt.Match(func(r Plan) { rec = r }, func() {})
	return rec, true, nil
}

// SavePlan writes a plan record atomically.
func SavePlan(data string, p *Plan) error {
	return historyconsentadapt.SaveRecord(data, *p)
}

// Selection is the selection the engine goes by (its defaults when it has none), with the retention.
func Selection(e *kb.Engine) (*kb.Selection, kb.Retention) {
	if e.Selection != nil {
		if s := e.Selection(); s != nil {
			return s, e.Retention()
		}
	}
	d := kb.Defaults()
	return &d, e.Retention()
}

// planChat is the driver's working view of one listed chat with its filing resolved.
type planChat struct {
	ID        string
	Name      string
	Kind      string
	Muted     bool
	Collapsed bool
	Done      bool
	Bot       bool
	Estimate  int
	FiledAs   string // the source the chat is filed under (the plan source when the list left it empty)
}

// consentRead is a chat the import reads with what the selection reads of it now.
type consentRead struct {
	chat planChat
	need kb.ReadPlan
}

// chatViews maps a plan record's chats to driver views, resolving the filing against the plan source.
func chatViews(rec Plan) []planChat {
	out := make([]planChat, 0, len(rec.Chats))
	for _, c := range rec.Chats {
		filed := c.FiledAs
		if filed == "" {
			filed = rec.Source
		}
		out = append(out, planChat{
			ID: c.ID, Name: c.Name, Kind: c.Kind, Muted: c.Muted, Collapsed: c.Collapsed,
			Done: c.Done, Bot: c.Bot, Estimate: c.Estimate, FiledAs: filed,
		})
	}
	return out
}

// chatOf finds a listed chat view by its source-local id.
func chatOf(p *Plan, id string) *planChat {
	views := chatViews(*p)
	for i := range views {
		if views[i].ID == id {
			return &views[i]
		}
	}
	return nil
}

// chatFacts are the selection's facts for a plan chat. Every chat the history driver lists or finds comes from a
// connector's chat-history capability, so it is a chat-domain fact: an empty or source-made-up kind is normalized
// to group by kb.ChatFacts.EffectiveKind — the same single rule daily ingestion uses for chat-domain sources
// (G2). The plan's synthetic Unlisted kind goes through the same normalization.
func chatFacts(connector string, c planChat) kb.ChatFacts {
	source := c.FiledAs
	if source == "" {
		source = connector
	}
	return kb.ChatFacts{Source: source, ID: c.ID, Kind: c.Kind, ChatDomain: true, Bot: c.Bot,
		Muted: c.Muted, Collapsed: c.Collapsed, Done: c.Done}
}

// Need is what the import reads of a chat now: the source's history read plan (the source's independent
// History[connector].Messages rules when configured, else the daily selection), its days bounded by the source's
// history back_days. Not Read: the chat is not read at all.
func Need(sel *kb.Selection, ret kb.Retention, connector string, c planChat) kb.ReadPlan {
	rp := sel.HistoryReadChat(ret, connector, chatFacts(connector, c))
	if !rp.Read {
		return kb.ReadPlan{}
	}
	if back := sel.BackDays(connector); back > 0 && back < rp.Days {
		rp.Days = back
	}
	return rp
}

// ListedChats maps the connector's listed chats to the candidates-route wire shape, applying the same overlay the
// plan stores (skip an empty id, clamp a negative estimate).
func ListedChats(list []connectorwire.HistoryChat) []connectorwire.HistoryChat {
	out := make([]connectorwire.HistoryChat, 0, len(list))
	for _, c := range list {
		if c.ID == "" {
			continue
		}
		c.Estimate = max(c.Estimate, 0)
		out = append(out, c)
	}
	return out
}

// NeedHistoryChat is the seam implementation for the selection candidates route: the same Need for a connector chat.
func NeedHistoryChat(sel *kb.Selection, ret kb.Retention, connector string, c connectorwire.HistoryChat) kb.ReadPlan {
	return Need(sel, ret, connector, planChat{
		ID: c.ID, Name: c.Name, Kind: c.Kind, Muted: c.Muted, Collapsed: c.Collapsed,
		Done: c.Done, Bot: c.Bot, Estimate: c.Estimate, FiledAs: c.Source,
	})
}

// unlistedNeed is what the selection reads of a chat the search finds outside the list (judged as a group).
func unlistedNeed(sel *kb.Selection, ret kb.Retention, connector string) kb.ReadPlan {
	return Need(sel, ret, connector, planChat{Kind: Unlisted})
}

// planReading are the plan's chats the selection reads anything of now.
func planReading(rec Plan, sel *kb.Selection, ret kb.Retention) []consentRead {
	var out []consentRead
	for _, c := range chatViews(rec) {
		if need := Need(sel, ret, rec.Source, c); need.Read {
			out = append(out, consentRead{chat: c, need: need})
		}
	}
	return out
}

// planGroups are the plan's chats by what the selection reads, largest estimate first within each group.
type planGroups struct {
	whole, personal, none []planChat
}

func groupPlan(rec Plan, sel *kb.Selection, ret kb.Retention) planGroups {
	var g planGroups
	for _, c := range chatViews(rec) {
		switch need := Need(sel, ret, rec.Source, c); {
		case !need.Read:
			g.none = append(g.none, c)
		case need.Whole:
			g.whole = append(g.whole, c)
		default:
			g.personal = append(g.personal, c)
		}
	}
	for _, list := range [][]planChat{g.whole, g.personal, g.none} {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Estimate != list[j].Estimate {
				return list[i].Estimate > list[j].Estimate
			}
			return list[i].Name < list[j].Name
		})
	}
	return g
}

// currentReads builds the core CurrentReads of the plan's chats and the unlisted group from the selection.
func currentReads(rec Plan, sel *kb.Selection, ret kb.Retention) historyconsent.CurrentReads {
	items := make([]historyconsent.ChatRead, 0, len(rec.Chats))
	for _, c := range chatViews(rec) {
		need := Need(sel, ret, rec.Source, c)
		items = append(items, historyconsent.NewChatRead(
			historyconsentadapt.ChatID(c.ID),
			historyconsentadapt.ReadOf(need.Read, need.Whole, need.Personal, need.Mine, need.Mentions, need.Context, need.MentionContext, need.Days, need.IgnoreBotSenders),
		))
	}
	u := unlistedNeed(sel, ret, rec.Source)
	unlisted := historyconsentadapt.ReadOf(u.Read, u.Whole, u.Personal, u.Mine, u.Mentions, u.Context, u.MentionContext, u.Days, u.IgnoreBotSenders)
	return historyconsent.NewCurrentReads(items, unlisted)
}

// widening compares the plan's approval with the selection now and returns the plain verdict.
func widening(rec Plan, sel *kb.Selection, ret kb.Retention) (assistantwire.KBHistoryWidening, error) {
	p, err := historyconsentadapt.RestorePlan(rec)
	if err != nil {
		return assistantwire.KBHistoryWidening{}, err
	}
	return historyconsentadapt.WideningView(p, currentReads(rec, sel, ret)), nil
}

// regeneratePlan lays the connector's current list over the plan record in place (the Regenerate transition).
func regeneratePlan(p *Plan, chats []connectorwire.HistoryChat, now time.Time) error {
	rec, err := historyconsentadapt.Apply(*p, historyconsentadapt.RegenerateCommand(chats, instant.At(now)))
	if err != nil {
		return err
	}
	*p = rec
	return nil
}

// revokePlan takes the approval back in place (the Revoke transition).
func revokePlan(p *Plan) error {
	rec, err := historyconsentadapt.Apply(*p, historyconsent.CommandRevoke())
	if err != nil {
		return err
	}
	*p = rec
	return nil
}

// approvePlan records the owner's approval of what the selection reads now, in place (the Approve transition).
func approvePlan(p *Plan, sel *kb.Selection, ret kb.Retention, now time.Time) error {
	cmd := historyconsentadapt.ApproveCommand(currentReads(*p, sel, ret), instant.At(now))
	rec, err := historyconsentadapt.Apply(*p, cmd)
	if err != nil {
		return err
	}
	*p = rec
	return nil
}

// historyMode is how a chat with need is read: whole (kb.HistoryFull) or only the personal rules (kb.HistoryAnchor),
// as its state and the chat's HistoryMode record.
func historyMode(need kb.ReadPlan) string {
	if need.Whole {
		return kb.HistoryFull
	}
	return kb.HistoryAnchor
}

// addUnlistedChats appends the anchor-found chats the plan does not list, as unlisted chats filed under their anchor
// source. It returns the added chat ids; the caller saves the record and runs the gate so the new widening ends the
// run until the owner approves again.
func addUnlistedChats(p *Plan, anchors []connectorwire.HistoryAnchor) ([]string, error) {
	added := make([]connectorwire.HistoryChat, 0)
	for _, a := range anchors {
		filed := a.Source
		if filed == p.Source {
			filed = ""
		}
		if chatOf(p, a.Chat) != nil {
			continue
		}
		added = append(added, connectorwire.HistoryChat{ID: a.Chat, Kind: Unlisted, Source: filed})
	}
	if len(added) == 0 {
		return nil, nil
	}
	if err := regeneratePlan(p, added, time.Now().UTC()); err != nil {
		return nil, err
	}
	ids := make([]string, len(added))
	for i, c := range added {
		ids[i] = c.ID
	}
	return ids, nil
}
