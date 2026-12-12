package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/activityread"
	"github.com/nwverse/persona/server/internal/assistant/agentdays"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/modapi"
)

func (p weeklyReviewPort) OwnerWords(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewWords, error) {
	words, _, err := activityread.OwnerWords(ctx, ownerWordsHost{p.s, p.s}, from, to, limit)
	out := make([]modapi.WeeklyReviewWords, len(words))
	for index, word := range words {
		out[index] = modapi.WeeklyReviewWords(word)
	}
	return out, err
}

// AgentLines reads what the Agents did from their own conversations (agentdays, #23224), not the per-turn triage's
// lines: the day digest condenses them in its one model call a day.
func (p weeklyReviewPort) AgentLines(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewAgentLine, error) {
	return agentdays.New(ownerWordsHost{p.s, p.s}).Lines(ctx, from, to, limit), nil
}

// OwnerAgentWords reads the owner's own messages to their Agents off the work events (source.OwnerInputEvent, kept 30
// days), each Agent named as its session is now; assistant conversations and every space's sessions are left out.
func (p weeklyReviewPort) OwnerAgentWords(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewAgentWords, error) {
	st := p.s.workDB()
	if st == nil {
		return nil, errors.New("no database on this hub")
	}
	events, err := st.WorkEvents(ctx, from)
	host := ownerWordsHost{p.s, p.s}
	return source.OwnerAgentWords(events, from, to, func(machine, session string) (string, string, bool) {
		return host.ActivityAgent(ctx, machine, session)
	}, limit), err
}

func (p weeklyReviewPort) ChatDays(ctx context.Context, from, to time.Time, maxBytes int) ([]modapi.WeeklyReviewChatDay, error) {
	engine, err := p.s.knowledge.Get(ctx)
	if err != nil {
		return nil, weeklyReviewKBErr(err)
	}
	days, _, err := activityread.ChatDays(ctx, engine, from, to, maxBytes)
	out := make([]modapi.WeeklyReviewChatDay, len(days))
	for index, day := range days {
		out[index] = modapi.WeeklyReviewChatDay{Chat: day.Chat, Date: day.Date, Kind: modapi.WeeklyReviewChatKind(day.Kind), Lines: day.Lines}
	}
	return out, err
}

func (p weeklyReviewPort) ProjectLines(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewLogLine, error) {
	engine, err := p.s.knowledge.Get(ctx)
	if err != nil {
		return nil, weeklyReviewKBErr(err)
	}
	lines, _ := activityread.Projects(engine.Store, from, to, limit)
	out := make([]modapi.WeeklyReviewLogLine, len(lines))
	for index, line := range lines {
		out[index] = modapi.WeeklyReviewLogLine(line)
	}
	return out, nil
}

func (p weeklyReviewPort) Meetings(ctx context.Context, from, to time.Time, limit int) ([]modapi.WeeklyReviewMeetingDigest, error) {
	engine, err := p.s.knowledge.Get(ctx)
	if err != nil {
		return nil, weeklyReviewKBErr(err)
	}
	meetings, _, err := activityread.Meetings(engine.Store, from, to, limit)
	out := make([]modapi.WeeklyReviewMeetingDigest, len(meetings))
	for index, meeting := range meetings {
		out[index] = modapi.WeeklyReviewMeetingDigest{At: meeting.At, Title: meeting.Title, Points: meeting.Points, Decisions: meeting.Decisions, Actions: meeting.Actions}
	}
	return out, err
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
	return p.s.models().PurposeModel("kb").Complete(ctx, system, user, maxTokens)
}
