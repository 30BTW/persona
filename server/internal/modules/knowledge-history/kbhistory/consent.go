package kbhistory

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// Unlisted marks a chat found by search outside the source listing.
const Unlisted = kb.HistoryUnlisted

// Plan is a host-held consent snapshot. The driver only sees its listing and decisions.
type Plan = kb.HistoryPlan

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
	s, stopped := kb.ReadHistoryStop(data)
	if !stopped {
		return Stop{}, false
	}
	return Stop{
		At:            s.At,
		historyReason: historyReason{Code: s.Code, Args: s.Args, Text: s.Text},
		By:            s.By,
		Source:        s.Source,
	}, true
}

// WriteStop writes the driver's STOP view through the adapter in the pre-K2 JSON shape.
func WriteStop(data string, st Stop) error {
	return kb.WriteHistoryStop(data, assistantwire.KBHistoryStop{
		At:     st.At,
		Code:   st.Code,
		Args:   st.Args,
		Text:   st.Text,
		By:     st.By,
		Source: st.Source,
	})
}

// RemoveStop removes STOP (resume); absence is not an error.
func RemoveStop(data string) error { return kb.RemoveHistoryStop(data) }

// LoadPlan reads a source's plan record; false when there is no plan file.
func LoadPlan(data, source string) (*Plan, bool, error) {
	return kb.LoadHistoryPlan(data, source)
}

func Selection(e *kb.Engine) (*kb.Selection, kb.Retention) {
	return e.HistorySelection()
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
	out := make([]planChat, 0, rec.ChatCount())
	for c := range rec.Chats() {
		filed := kb.HistoryChatFacts(rec.Source(), c).Source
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

func chatFacts(connector string, c planChat) kb.ChatFacts {
	return kb.HistoryChatFacts(connector, connectorwire.HistoryChat{Source: c.FiledAs, ID: c.ID, Kind: c.Kind,
		Bot: c.Bot, Muted: c.Muted, Collapsed: c.Collapsed, Done: c.Done})
}

func Need(sel *kb.Selection, ret kb.Retention, connector string, c planChat) kb.ReadPlan {
	return sel.HistoryNeed(ret, connector, chatFacts(connector, c))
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

// unlistedNeed is what the selection reads of a chat the search finds outside the list (judged as a group).
func unlistedNeed(sel *kb.Selection, ret kb.Retention, connector string) kb.ReadPlan {
	return Need(sel, ret, connector, planChat{Kind: Unlisted})
}

// planReading are the plan's chats the selection reads anything of now.
func planReading(rec Plan, sel *kb.Selection, ret kb.Retention) []consentRead {
	var out []consentRead
	for _, c := range chatViews(rec) {
		if need := Need(sel, ret, rec.Source(), c); need.Read {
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
		switch need := Need(sel, ret, rec.Source(), c); {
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

// historyMode is how a chat with need is read: whole (kb.HistoryFull) or only the personal rules (kb.HistoryAnchor),
// as its state and the chat's HistoryMode record.
func historyMode(need kb.ReadPlan) string {
	if need.Whole {
		return kb.HistoryFull
	}
	return kb.HistoryAnchor
}

// unlistedChats also runs during completion checks. Index the plan once
// instead of rebuilding its chat views for each cached search hit.
func unlistedChats(p *Plan, anchors []connectorwire.HistoryAnchor) []connectorwire.HistoryChat {
	listed := make(map[string]bool, p.ChatCount())
	for c := range p.Chats() {
		listed[c.ID] = true
	}
	added := make([]connectorwire.HistoryChat, 0)
	for _, a := range anchors {
		filed := a.Source
		if filed == p.Source() {
			filed = ""
		}
		if a.Chat == "" || listed[a.Chat] {
			continue
		}
		added = append(added, connectorwire.HistoryChat{ID: a.Chat, Kind: Unlisted, Source: filed})
	}
	return added
}
