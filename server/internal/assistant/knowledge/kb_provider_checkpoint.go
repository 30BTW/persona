package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/historyconsent"
	"github.com/nwverse/persona/server/internal/kb/historyconsent/historyconsentadapt"
)

// kbHistoryCheckpoint is the core-owned projection of the host importer's durable progress for the chat an installed
// provider's binding names (kb.import_checkpoint, and the fresh recheck in kb.sent_markers). K2 moved the consent
// plan, its rules and this projection out of the optional knowledge-history module into internal/kb/historyconsent,
// so the checkpoint answers with the module compiled out (persona_core_only, persona_without_knowledge_history) or
// switched off for imports the host still holds on disk. The module's driver keeps running the import while present.
func (c *Component) kbHistoryCheckpoint(ctx context.Context, b assistantwire.KBImportProvider, history *assistantwire.KBHistory, day string) (*kb.Engine, wire.KBImportCheckpointResult, bool) {
	engine, err := c.Get(ctx)
	if err != nil {
		return nil, wire.KBImportCheckpointResult{}, false
	}
	cp, ok := lookupHistoryCheckpoint(engine, history, b, day, time.Now())
	return engine, cp, ok
}

// historyCheckpoint resolves the binding's exact connector/chat and returns the wire projection.
func lookupHistoryCheckpoint(e *kb.Engine, cfg *assistantwire.KBHistory, binding assistantwire.KBImportProvider, day string, now time.Time) (wire.KBImportCheckpointResult, bool) {
	connector := binding.Connector.String()
	chatID := kb.ChatID(binding.FiledAs, string(binding.SourceID))
	cp, ok := historyCheckpointForChat(e, cfg, connector, binding.FiledAs, string(binding.SourceID), chatID, day, now)
	if !ok {
		return wire.KBImportCheckpointResult{}, false
	}
	// The caller rechecks the installation binding; the projection also proves the matched plan chat is exactly the
	// bound source chat and filing (the old module seam's wrapper check).
	if cp.SourceID != string(binding.SourceID) || cp.FiledAs != binding.FiledAs {
		return wire.KBImportCheckpointResult{}, false
	}
	return wire.KBImportCheckpointResult{
		Approval: cp.Approval,
		State:    wire.KBImportState(cp.State),
		Read:     cp.Read,
		Written:  cp.Written,
	}, true
}

// historyCheckpoint is the progress of one owner-approved chat. SourceID and FiledAs are checked against the host's
// installation binding before any result is sent.
type historyCheckpointView struct {
	State    string
	Read     int
	Written  int
	Approval string
	SourceID string `json:"-"`
	FiledAs  string `json:"-"`
}

// historyCheckpointForChat reads the host importer's durable progress for an exact chat. A missing plan, a stopped
// import or an ambiguous archive identity all withhold the projection.
func historyCheckpointForChat(e *kb.Engine, cfg *assistantwire.KBHistory, connector, bindingFiledAs, bindingSourceID, chatID, day string, now time.Time) (historyCheckpointView, bool) {
	if e == nil || e.Store == nil || e.Store.ReadOnly() || cfg == nil || !cfg.On() || connector == "" ||
		connector != kb.SafeID(connector) || chatID == "" || chatID != kb.SafeID(chatID) {
		return historyCheckpointView{}, false
	}
	if _, ok := cfg.Source(connector); !ok {
		return historyCheckpointView{}, false
	}
	if stop, err := historyconsentadapt.ReadStop(e.Store.Dir); err != nil || !stop.IsNone() {
		return historyCheckpointView{}, false
	}
	recOpt, err := historyconsentadapt.LoadRecord(e.Store.Dir, connector)
	if err != nil {
		return historyCheckpointView{}, false
	}
	rec, ok := optRecord(recOpt)
	if !ok || rec.Source != connector || rec.ApprovedAt == nil {
		return historyCheckpointView{}, false
	}
	sel, ret := consentSelection(e)
	if sel.Stopgap() {
		return historyCheckpointView{}, false
	}
	plan, err := historyconsentadapt.RestorePlan(rec)
	if err != nil {
		return historyCheckpointView{}, false
	}
	if w := historyconsentadapt.WideningView(plan, consentCurrentReads(rec, sel, ret, connector)); w.Changed {
		return historyCheckpointView{}, false
	}
	var matched *historyCheckpointChat
	for i := range rec.Chats {
		c := &rec.Chats[i]
		filed := c.FiledAs
		if filed == "" {
			filed = connector
		}
		if kb.ChatID(filed, c.ID) == chatID {
			if matched != nil || c.ID == "" {
				return historyCheckpointView{}, false
			}
			matched = &historyCheckpointChat{
				id: c.ID, kind: c.Kind, filed: filed,
				bot: c.Bot, muted: c.Muted, collapsed: c.Collapsed, done: c.Done,
			}
		}
	}
	if matched == nil {
		return historyCheckpointView{}, false
	}
	cID, filed := matched.id, matched.filed
	need := consentNeed(sel, ret, connector, matched.id, matched.kind, matched.bot, matched.muted, matched.collapsed, matched.done, filed)
	approved, explicitlyListed := rec.Approved[cID]
	coreNeed := historyconsentadapt.ReadOf(need.Read, need.Whole, need.Personal, need.Mine, need.Mentions, need.Context, need.MentionContext, need.Days, need.IgnoreBotSenders)
	coreApproved := historyconsentadapt.ReadOf(approved.Read, approved.Whole, approved.Personal, approved.Mine, approved.Mentions, approved.Context, approved.MentionContext, approved.Days, approved.IgnoreBotSenders)
	if !explicitlyListed || !need.Read || coreNeed.Wider(coreApproved) {
		return historyCheckpointView{}, false
	}
	archived, exists := e.Store.Chat(chatID)
	if exists && (archived.ID != chatID || archived.Source != filed || archived.SourceID != cID ||
		archived.Connector != connector && !(archived.Connector == "" && filed == connector)) {
		return historyCheckpointView{}, false
	}
	if day != "" {
		// Sent markers cover only the owner's messages. Other message rules (such as mentions) may retain this chat
		// for a longer time. Judge the owner's marker with the same per-source history view as the read plan.
		facts := consentChatFacts(connector, matched.id, matched.kind, matched.bot, matched.muted, matched.collapsed, matched.done, filed)
		mine := sel.HistoryEvaluate(ret, connector, facts, kb.MessageFacts{Mine: true})
		if !mine.Store || mine.Days <= 0 {
			return historyCheckpointView{}, false
		}
		zone := e.Store.Zone()
		today := now.In(zone)
		date, err := time.ParseInLocation(time.DateOnly, day, zone)
		if !exists || err != nil || date.Format(time.DateOnly) != day || day > today.Format(time.DateOnly) ||
			day < today.AddDate(0, 0, -min(need.Days, mine.Days)).Format(time.DateOnly) {
			return historyCheckpointView{}, false
		}
	}
	// Hash only the approval's identity, never the moving cursor or message data.
	data, _ := json.Marshal(struct {
		Connector, Filing, SourceID string
		GeneratedAt, ApprovedAt     time.Time
		Need                        kb.ReadPlan
	}{connector, filed, cID, rec.GeneratedAt, *rec.ApprovedAt, need})
	sum := sha256.Sum256(data)
	out := historyCheckpointView{State: "pending", Approval: hex.EncodeToString(sum[:]), SourceID: cID, FiledAs: filed}
	st, exists, err := e.Store.HistoryState(chatID)
	if err != nil {
		return historyCheckpointView{}, false
	}
	if !exists {
		return out, true
	}
	// Before the writer recorded the raw identity, let matching canonical archive metadata establish ownership for
	// an existing checkpoint.
	if st.Source != filed || st.Connector != "" && st.Connector != connector || st.SourceID != "" && st.SourceID != cID ||
		(st.Connector == "" || st.SourceID == "") && archived == nil ||
		st.Plan == nil || !st.Plan.Read || st.Plan.Wider(need) || need.Wider(*st.Plan) ||
		st.Read < 0 || st.Written < 0 {
		return historyCheckpointView{}, false
	}
	switch st.State {
	case kb.HistoryRunning, kb.HistoryPaused, kb.HistoryDone, kb.HistoryError, kb.HistoryUnreadable:
		out.State, out.Read, out.Written = st.State, st.Read, st.Written
		return out, true
	default:
		return historyCheckpointView{}, false
	}
}

// historyCheckpointChat is the matched plan chat's identity and selection facts.
type historyCheckpointChat struct {
	id, kind, filed             string
	bot, muted, collapsed, done bool
}

// consentSelection is the engine's selection with the defaults when it has none (the kbhistory Selection helper).
func consentSelection(e *kb.Engine) (*kb.Selection, kb.Retention) {
	if e.Selection != nil {
		if s := e.Selection(); s != nil {
			return s, e.Retention()
		}
	}
	d := kb.Defaults()
	return &d, e.Retention()
}

// consentChatFacts builds the selection facts for a plan/checkpoint chat. These chats all come from the
// chat-history protocol, so the facts are chat-domain: an empty or source-made-up kind is normalized to group by
// kb.ChatFacts.EffectiveKind, the same single rule the daily path uses for chat-domain sources (G2).
func consentChatFacts(connector, id, kind string, bot, muted, collapsed, done bool, filed string) kb.ChatFacts {
	source := filed
	if source == "" {
		source = connector
	}
	return kb.ChatFacts{Source: source, ID: id, Kind: kind, ChatDomain: true, Bot: bot,
		Muted: muted, Collapsed: collapsed, Done: done}
}

// consentNeed is the selection's read plan for a plan chat under the source's history rules, with the source's
// back_days cap.
func consentNeed(sel *kb.Selection, ret kb.Retention, connector, id, kind string, bot, muted, collapsed, done bool, filed string) kb.ReadPlan {
	rp := sel.HistoryReadChat(ret, connector, consentChatFacts(connector, id, kind, bot, muted, collapsed, done, filed))
	if !rp.Read {
		return kb.ReadPlan{}
	}
	if back := sel.BackDays(connector); back > 0 && back < rp.Days {
		rp.Days = back
	}
	return rp
}

// consentCurrentReads builds the core CurrentReads of every listed chat and the unlisted group for the widening rule.
func consentCurrentReads(rec historyconsentadapt.Record, sel *kb.Selection, ret kb.Retention, connector string) historyconsent.CurrentReads {
	items := make([]historyconsent.ChatRead, 0, len(rec.Chats))
	for i := range rec.Chats {
		c := &rec.Chats[i]
		filed := c.FiledAs
		if filed == "" {
			filed = connector
		}
		need := consentNeed(sel, ret, connector, c.ID, c.Kind, c.Bot, c.Muted, c.Collapsed, c.Done, filed)
		items = append(items, historyconsent.NewChatRead(
			historyconsentadapt.ChatID(c.ID),
			historyconsentadapt.ReadOf(need.Read, need.Whole, need.Personal, need.Mine, need.Mentions, need.Context, need.MentionContext, need.Days, need.IgnoreBotSenders),
		))
	}
	u := consentNeed(sel, ret, connector, "", historyconsentUnlistedKind, false, false, false, false, "")
	unlisted := historyconsentadapt.ReadOf(u.Read, u.Whole, u.Personal, u.Mine, u.Mentions, u.Context, u.MentionContext, u.Days, u.IgnoreBotSenders)
	return historyconsent.NewCurrentReads(items, unlisted)
}

const historyconsentUnlistedKind = "unlisted"

func optRecord(o opt.Option[historyconsentadapt.Record]) (historyconsentadapt.Record, bool) {
	var r historyconsentadapt.Record
	found := false
	o.Match(func(v historyconsentadapt.Record) { r, found = v, true }, func() {})
	return r, found
}
