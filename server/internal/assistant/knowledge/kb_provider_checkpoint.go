package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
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
	if _, stopped := kb.ReadHistoryStop(e.Store.Dir); stopped {
		return historyCheckpointView{}, false
	}
	p, ok, err := kb.LoadHistoryPlan(e.Store.Dir, connector)
	if err != nil || !ok || p.Source() != connector {
		return historyCheckpointView{}, false
	}
	sel, ret := e.HistorySelection()
	facts, need, ok := p.ApprovedChat(sel, ret, chatID)
	if !ok {
		return historyCheckpointView{}, false
	}
	cID, filed := facts.ID, facts.Source
	archived, exists := e.Store.Chat(chatID)
	if exists && (archived.ID != chatID || archived.Source != filed || archived.SourceID != cID ||
		archived.Connector != connector && !(archived.Connector == "" && filed == connector)) {
		return historyCheckpointView{}, false
	}
	if day != "" {
		// Sent markers cover only the owner's messages. Other message rules (such as mentions) may retain this chat
		// for a longer time. Judge the owner's marker with the same per-source history view as the read plan.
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
	}{connector, filed, cID, p.GeneratedAt(), *p.ApprovedAt(), need})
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
