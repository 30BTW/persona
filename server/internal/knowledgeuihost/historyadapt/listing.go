package historyadapt

import (
	"cmp"
	"slices"
	"sort"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func stopReason(s history.KBHistoryStop) historyReason {
	return historyReason{Code: s.Code, Args: s.Args, Text: s.Text}
}

func archiveID(source, id string) string { return textfmt.SafeID(source + "-" + id) }

func matchesCheckpoint(source string, st history.HistoryState, chat history.HistoryChat) bool {
	return st.Source == cmp.Or(chat.Source, source) && (st.Connector == "" || st.Connector == source) && (st.SourceID == "" || string(st.SourceID) == chat.ID)
}

func chatCheckpoint(a assistantwire.KBHistoryAssets, source string, c history.HistoryChat) (history.HistoryState, bool, error) {
	st, found, err := a.HistoryState(archiveID(c.Source, c.ID))
	if found && !matchesCheckpoint(source, st, c) {
		return history.HistoryState{}, false, err
	}
	return st, found, err
}

// consentRead is a chat the import reads with what the selection reads of it now.
type consentRead struct {
	chat history.HistoryChat
	need history.ReadPlan
}

func chatViews(rec assistantwire.KBHistoryPlan) []history.HistoryChat {
	out := make([]history.HistoryChat, 0, rec.ChatCount())
	for c := range rec.Chats() {
		if c.Source == "" {
			c.Source = rec.Source()
		}
		out = append(out, c)
	}
	return out
}

// chatOf finds a listed chat view by its source-local id.
func chatOf(p assistantwire.KBHistoryPlan, id string) *history.HistoryChat {
	views := chatViews(p)
	for i := range views {
		if views[i].ID == id {
			return &views[i]
		}
	}
	return nil
}

// listedChats maps the connector's listed chats to the candidates-route wire shape, applying the same overlay the
// plan stores (skip an empty id, clamp a negative estimate).
func listedChats(list []history.HistoryChat) []history.HistoryChat {
	out := make([]history.HistoryChat, 0, len(list))
	for _, c := range list {
		if c.ID == "" {
			continue
		}
		c.Estimate = max(c.Estimate, 0)
		out = append(out, c)
	}
	return out
}

// planReading are the plan's chats the selection reads anything of now.
func planReading(rec assistantwire.KBHistoryPlan, sel assistantwire.KBHistoryRules) []consentRead {
	var out []consentRead
	for _, c := range chatViews(rec) {
		if need := sel.Need(rec.Source(), c); need.Read {
			out = append(out, consentRead{chat: c, need: need})
		}
	}
	return out
}

// Only an approved plan with outstanding work can require owner action.
// Missing or unreadable checkpoints cannot establish completion.
// Failed chats are terminal on automatic wakes. The owner can still
// review their scope and explicitly requeue them.
func pendingImport(a assistantwire.KBHistoryAssets, p assistantwire.KBHistoryPlan, searchable bool) bool {
	if p.ApprovedAt() == nil {
		return false
	}
	for _, r := range planReading(p, a.Selection()) {
		st, found, err := chatCheckpoint(a, p.Source(), r.chat)
		if err != nil || !found || !st.Finished() || !covers(st.Plan, r.need) {
			return true
		}
	}
	if !searchable {
		return false
	}
	pending, _ := searchOutstanding(a, p)
	return pending
}

func searchOutstanding(a assistantwire.KBHistoryAssets, p assistantwire.KBHistoryPlan) (bool, error) {
	need := a.Selection().Need(p.Source(), history.HistoryChat{Kind: "unlisted"})
	if !need.Read {
		if !slices.ContainsFunc(planReading(p, a.Selection()), func(r consentRead) bool { return !r.need.Whole }) {
			return false, nil
		}
	}
	st, err := loadHistoryAnchorsSummary(a.DataDir(), p.Source())
	if err != nil {
		return true, err
	}
	since := st.Since
	if since.IsZero() && len(st.Years) > 0 {
		since = st.Years[len(st.Years)-1].Since
	}
	if !st.Done || need.Read && need.Days > 0 && !since.IsZero() && a.CutoffFor(need.Days).Before(since) {
		return true, nil
	}
	if need.Read {
		listed := make(map[string]bool, p.ChatCount())
		for c := range p.Chats() {
			listed[c.ID] = true
		}
		for _, id := range st.chatOrder {
			if !listed[id] {
				return true, nil
			}
		}
	}
	return false, nil
}

// planGroups are the plan's chats by what the selection reads, largest estimate first within each group.
type planGroups struct {
	whole, personal, none []history.HistoryChat
}

func groupPlan(rec assistantwire.KBHistoryPlan, sel assistantwire.KBHistoryRules) planGroups {
	var g planGroups
	for _, c := range chatViews(rec) {
		switch need := sel.Need(rec.Source(), c); {
		case !need.Read:
			g.none = append(g.none, c)
		case need.Whole:
			g.whole = append(g.whole, c)
		default:
			g.personal = append(g.personal, c)
		}
	}
	for _, list := range [][]history.HistoryChat{g.whole, g.personal, g.none} {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Estimate != list[j].Estimate {
				return list[i].Estimate > list[j].Estimate
			}
			return list[i].Name < list[j].Name
		})
	}
	return g
}
