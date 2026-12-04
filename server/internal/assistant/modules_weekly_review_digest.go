package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// What the weekly review's day digests read through the core (modapi.WeeklyReviewPort, #19125): the owner's own words
// to Persona, the Agents' turn conclusions, the knowledge base's chats and mail of the day, project timelines and
// meeting minutes. Health is never among them: the Health space, conversations hidden for health and recordings kept
// in a track are left out; and although health information does not go into the knowledge base
// (docs/assistant/health.md), whatever in it is marked as health is left out too (weeklyReviewKBHealth).

// weeklyReviewWordsMax is the most of one message a digest reads.
const weeklyReviewWordsMax = 1500

// weeklyReviewWordsStore is the chat search index's reading of the owner's own messages (db/assistant_search.go).
type weeklyReviewWordsStore interface {
	SearchUserItemsBetween(ctx context.Context, from, to time.Time, limit int) ([]db.SearchHitRow, error)
}

var _ weeklyReviewWordsStore = (*db.DB)(nil)

// OwnerWords reads the search index, which holds the conversations of the assistant's own space and of their user turns
// only the owner's words, never what Persona delivered there for someone else (chatsearch.IndexText, #22046); the
// conversations an extension may not see (those hidden for health, ownConversations) are left out too.
func (p weeklyReviewPort) OwnerWords(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewWords, error) {
	st, ok := p.s.store().(weeklyReviewWordsStore)
	if !ok || st == nil {
		return nil, errors.New("no database on this hub")
	}
	list, main, err := p.s.ownConversations(ctx, true)
	if err != nil {
		return nil, err
	}
	titles := make(map[[2]string]string, len(list))
	for _, c := range list {
		if runSpace(c) == SpaceHealth { // hidden from extensions already; never read here either way
			continue
		}
		titles[[2]string{c.MachineID, c.SessionID}] = conversationName(c, main)
	}
	rows, err := st.SearchUserItemsBetween(ctx, from, to, 2*limit)
	if err != nil {
		return nil, err
	}
	out := make([]modapi.WeeklyReviewWords, 0, min(len(rows), limit))
	for _, r := range rows {
		title, ok := titles[[2]string{r.MachineID, r.SessionID}]
		text := strings.TrimSpace(r.Body)
		if !ok || text == "" || strings.HasPrefix(text, "/") || prompts.ParseInjected(text) != nil {
			continue
		}
		out = append(out, modapi.WeeklyReviewWords{At: r.TS, Conversation: title, Text: textfmt.Clip(text, weeklyReviewWordsMax)})
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// AgentLines reads the triage's turn events (session_work_events, kept 30 days): one line each, the Agent named as its
// session is now. Assistant conversations and every space's sessions (Health among them) are left out.
func (p weeklyReviewPort) AgentLines(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewAgentLine, error) {
	st := p.s.workDB()
	if st == nil {
		return nil, errors.New("no database on this hub")
	}
	events, err := st.WorkEvents(ctx, from)
	if err != nil {
		return nil, err
	}
	var out []modapi.WeeklyReviewAgentLine
	for _, e := range events {
		if e.Kind != "triaged" || e.At.Before(from) || !e.At.Before(to) {
			continue
		}
		line, _ := e.Detail["line"].(string)
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		c, ok := p.s.nodeSession(e.MachineID, e.SessionID)
		if !ok || c.Assistant || runSpace(c) != "" {
			continue
		}
		// The devices' rows do not mark the assistant's conversations: its machine knows them by their directory.
		if m, found := p.s.fleetMachine(e.MachineID); found && m.isAssistant(c) {
			continue
		}
		out = append(out, modapi.WeeklyReviewAgentLine{At: e.At, Agent: ownTitle(c), Dir: c.Cwd, Line: textfmt.Clip(line, weeklyReviewWordsMax)})
	}
	slices.SortStableFunc(out, func(a, b modapi.WeeklyReviewAgentLine) int { return a.At.Compare(b.At) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// OwnerAgentWords reads the owner's own messages to their Agents off the work events (owner_agent_words.go, kept 30
// days), each Agent named as its session is now. Assistant conversations and every space's sessions (Health among
// them) are left out, as AgentLines leaves them out.
func (p weeklyReviewPort) OwnerAgentWords(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewAgentWords, error) {
	st := p.s.workDB()
	if st == nil {
		return nil, errors.New("no database on this hub")
	}
	events, err := st.WorkEvents(ctx, from)
	if err != nil {
		return nil, err
	}
	var out []modapi.WeeklyReviewAgentWords
	for _, e := range events {
		if e.Kind != ownerAgentInputEvent || e.At.Before(from) || !e.At.Before(to) {
			continue
		}
		text := ownerAgentInputText(e.Detail)
		if text == "" {
			continue
		}
		c, ok := p.s.nodeSession(e.MachineID, e.SessionID)
		if !ok || c.Assistant || runSpace(c) != "" {
			continue
		}
		// The devices' rows do not mark the assistant's conversations: its machine knows them by their directory.
		if m, found := p.s.fleetMachine(e.MachineID); found && m.isAssistant(c) {
			continue
		}
		out = append(out, modapi.WeeklyReviewAgentWords{At: e.At, Agent: ownTitle(c), Dir: c.Cwd, Text: textfmt.Clip(text, weeklyReviewWordsMax)})
	}
	slices.SortStableFunc(out, func(a, b modapi.WeeklyReviewAgentWords) int { return a.At.Compare(b.At) })
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// ChatDays reads each knowledge-base chat that had a message since from, day by day over the local dates the window
// touches, until maxBytes of lines.
func (p weeklyReviewPort) ChatDays(ctx context.Context, from, to time.Time, maxBytes int) ([]modapi.WeeklyReviewChatDay, error) {
	e, err := p.s.knowledge.Get(ctx)
	if err != nil {
		return nil, weeklyReviewKBErr(err)
	}
	loc := p.s.location(ctx)
	dates := weeklyReviewDates(from, to, loc)
	chats := e.Store.Chats()
	health := weeklyReviewKBHealth{st: e.Store}
	slices.SortFunc(chats, func(a, b *kb.Chat) int { return strings.Compare(a.ID, b.ID) })
	var out []modapi.WeeklyReviewChatDay
	used := 0
	for _, date := range dates {
		for _, c := range chats {
			if c.LastAt.Before(from) || health.tagged(c.Tagging) {
				continue
			}
			msgs, _, _, err := e.Day(c.ID, date)
			if err != nil || len(msgs) == 0 {
				continue
			}
			day := modapi.WeeklyReviewChatDay{Chat: c.Name, Kind: modapi.WeeklyReviewChatKindChat, Date: date}
			if c.Source == "mail" {
				day.Kind = modapi.WeeklyReviewChatKindMail
			}
			for _, m := range msgs {
				if used+len(m.Text) > maxBytes {
					break
				}
				used += len(m.Text)
				day.Lines = append(day.Lines, m.Text)
			}
			if len(day.Lines) > 0 {
				out = append(out, day)
			}
			if used >= maxBytes {
				return out, nil
			}
		}
	}
	return out, nil
}

// ProjectLines reads the live projects' timelines, keeping the lines dated on the window's local dates.
func (p weeklyReviewPort) ProjectLines(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewLogLine, error) {
	e, err := p.s.knowledge.Get(ctx)
	if err != nil {
		return nil, weeklyReviewKBErr(err)
	}
	dates := weeklyReviewDates(from, to, p.s.location(ctx))
	var out []modapi.WeeklyReviewLogLine
	health := weeklyReviewKBHealth{st: e.Store}
	for _, proj := range e.Store.Projects() {
		if !proj.Live() || proj.Status == "ignored" || health.tagged(proj.Tagging) || health.linked(proj.Items) {
			continue
		}
		for _, line := range e.Store.Log(proj.Slug, 200) {
			if date, ok := strings.CutPrefix(line, "- "); ok && len(date) >= 10 && slices.Contains(dates, date[:10]) {
				out = append(out, modapi.WeeklyReviewLogLine{Project: proj.Name, Line: textfmt.Clip(line, weeklyReviewWordsMax)})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b modapi.WeeklyReviewLogLine) int { return strings.Compare(a.Line, b.Line) })
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// Meetings reads the knowledge base's recorded meetings that started in the window and have minutes; a recording kept
// in a track (a space's, Health's among them) is never in the knowledge base's list.
func (p weeklyReviewPort) Meetings(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewMeetingDigest, error) {
	e, err := p.s.knowledge.Get(ctx)
	if err != nil {
		return nil, weeklyReviewKBErr(err)
	}
	var out []modapi.WeeklyReviewMeetingDigest
	health := weeklyReviewKBHealth{st: e.Store}
	for _, r := range e.Store.Recordings() {
		if !r.IsMeeting() || r.StartedAt.Before(from) || !r.StartedAt.Before(to) || health.tagged(r.Tagging) ||
			health.linked(r.Items) || health.meeting(r.Meeting) || health.meeting(r.ImportedMeeting) {
			continue
		}
		m, err := e.Store.ReadMinutes(string(r.ID))
		if err != nil || m == nil {
			continue
		}
		meeting := modapi.WeeklyReviewMeetingDigest{Title: m.Title, At: r.StartedAt}
		for _, pt := range m.Points {
			meeting.Points = append(meeting.Points, pt.Text)
		}
		for _, d := range m.Decisions {
			meeting.Decisions = append(meeting.Decisions, d.Text)
		}
		for _, a := range m.Actions {
			meeting.Actions = append(meeting.Actions, a.What)
		}
		out = append(out, meeting)
	}
	slices.SortFunc(out, func(a, b modapi.WeeklyReviewMeetingDigest) int { return a.At.Compare(b.At) })
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// weeklyReviewKBErr: a knowledge base switched off has nothing to read (no error); one not open yet is read later.
func weeklyReviewKBErr(err error) error {
	if errors.Is(err, knowledge.ErrKBOff) {
		return nil
	}
	return err
}

// Summarize is one call of the information-processing model (purpose kb, as memory dreaming's).
func (p weeklyReviewPort) Summarize(ctx context.Context, system, user string, maxTokens int) (string, error) {
	return p.s.purposeModel("kb").Complete(ctx, system, user, maxTokens)
}

// weeklyReviewKBHealth recognizes what in the knowledge base is marked as health, so a review never reads it: an
// entry tagged health, a document in the health category (or marked sensitive with no category, which could be), and a
// project or meeting linked to such an item (a doctor's appointment on the calendar, a health document).
type weeklyReviewKBHealth struct{ st *kb.Store }

// weeklyReviewHealthTags are the tags that mark an entry as about health: the tagger writes English tags, and older
// entries may carry the Chinese one.
var weeklyReviewHealthTags = []string{"health", "健康"} // i18n-ignore: tag values the knowledge base holds

func (h weeklyReviewKBHealth) tagged(t kb.Tagging) bool {
	return slices.ContainsFunc(t.Tags, func(tag string) bool {
		return slices.ContainsFunc(weeklyReviewHealthTags, func(health string) bool { return strings.EqualFold(strings.TrimSpace(tag), health) })
	})
}

// item says whether the item kind/id is a health one; an item that is not there is not.
func (h weeklyReviewKBHealth) item(kind, id string) bool {
	it, ok := h.st.Item(kind, id)
	if !ok {
		return false
	}
	category := strings.TrimSpace(it.Category)
	return strings.EqualFold(category, categoryHealth) || it.Sensitive && category == "" || h.tagged(it.Tagging)
}

// linked says whether any of refs ("<kind>/<id>") is a health item.
func (h weeklyReviewKBHealth) linked(refs []string) bool {
	return slices.ContainsFunc(refs, func(ref string) bool {
		kind, id, ok := strings.Cut(ref, "/")
		return ok && h.item(kind, id)
	})
}

func (h weeklyReviewKBHealth) meeting(m *recordingwire.MeetingRef) bool {
	return m != nil && h.item(string(m.Kind), string(m.ID))
}

// weeklyReviewDates are the local dates (YYYY-MM-DD) [from, to) touches, in order (a month at most).
func weeklyReviewDates(from, to time.Time, loc *time.Location) []string {
	first := from.In(loc)
	end := to.Add(-time.Nanosecond).In(loc).Format(time.DateOnly)
	day := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, loc)
	var out []string
	for range 32 {
		date := day.Format(time.DateOnly)
		out = append(out, date)
		if date >= end {
			break
		}
		day = day.AddDate(0, 0, 1)
	}
	return out
}
