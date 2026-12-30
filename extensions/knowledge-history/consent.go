package main

import (
	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
)

// Unlisted marks a chat found by search outside the source listing.
const Unlisted = "unlisted"

func archiveID(source, id string) string { return textfmt.SafeID(source + "-" + id) }

// consentRead is a chat the import reads with what the selection reads of it now.
type consentRead struct {
	chat history.HistoryChat
	need history.ReadPlan
}

// chatViews maps a plan record's chats to driver views, resolving the filing against the plan source.
func chatViews(rec Plan) []history.HistoryChat {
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
func chatOf(p Plan, id string) *history.HistoryChat {
	views := chatViews(p)
	for i := range views {
		if views[i].ID == id {
			return &views[i]
		}
	}
	return nil
}

// unlistedNeed is what the selection reads of a chat the search finds outside the list (judged as a group).
func unlistedNeed(sel Rules, connector string) history.ReadPlan {
	return sel.Need(connector, history.HistoryChat{Kind: Unlisted})
}

// planReading are the plan's chats the selection reads anything of now.
func planReading(rec Plan, sel Rules) []consentRead {
	var out []consentRead
	for _, c := range chatViews(rec) {
		if need := sel.Need(rec.Source(), c); need.Read {
			out = append(out, consentRead{chat: c, need: need})
		}
	}
	return out
}

// historyMode is how a chat with need is read: whole (history.HistoryFull) or only the personal rules (history.HistoryAnchorMode),
// as its state and the chat's HistoryMode record.
func historyMode(need history.ReadPlan) string {
	if need.Whole {
		return history.HistoryFull
	}
	return history.HistoryAnchorMode
}

func unlistedChatsFromIndex(p Plan, order []string, sources map[string]string) []history.HistoryChat {
	listed := make(map[string]bool, p.ChatCount())
	for c := range p.Chats() {
		listed[c.ID] = true
	}
	added := make([]history.HistoryChat, 0)
	for _, chat := range order {
		if chat == "" || listed[chat] {
			continue
		}
		filed := sources[chat]
		if filed == p.Source() {
			filed = ""
		}
		listed[chat] = true
		added = append(added, history.HistoryChat{ID: chat, Kind: Unlisted, Source: filed})
	}
	return added
}
