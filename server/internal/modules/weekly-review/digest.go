package weeklyreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The day digests (docs/assistant/weekly-review.md "Day digests"): what the owner wrote to Persona, what the Agents
// concluded, the day's chats and mail, project timelines and meeting minutes are read through the port (never health)
// and condensed by the owner's information-processing model into a few points; no raw text is kept. A whole day's
// digest is kept for about five weeks, so a review reads its days' digests instead of the sources again; a day not
// over yet is condensed up to the moment and not kept. While the review is scheduled, each day is digested early the
// next morning, so the week's review finds its days ready.

const (
	digestKey = "digest."
	// digestKeptDays is how long a day's digest is kept: a review looks back seven days, and one prepared again a few
	// weeks later still finds its days.
	digestKeptDays = 35
	// digestAfter is how long after midnight yesterday is digested: messages and minutes that arrive late are in.
	digestAfter = 3 * time.Hour
	// digestRetry is how long the daily digest waits after a failed try.
	digestRetry   = time.Hour
	digestTimeout = 2 * time.Minute
	// The bounds of one day's reading.
	digestWords     = 200
	digestAgents    = 150
	digestChatBytes = 24 << 10
	digestLines     = 100
	digestMeetings  = 10
	// digestTokens and digestTextMax bound the model's answer and what is kept of it.
	digestTokens  = 900
	digestTextMax = 2000
)

// errSummarize marks a day that was read but could not be condensed (no model set up, or the call failed).
var errSummarize = errors.New("the model could not condense the day")

// contentOn is which of the sources a digest reads the settings switch on.
type contentOn struct {
	conversations, agents, chats, knowledge bool
}

func contentOf(s assistantwire.WeeklyReviewSettingsSources) contentOn {
	return contentOn{conversations: s.Conversations, agents: s.Agents, chats: s.Chats, knowledge: s.Knowledge}
}

func (o contentOn) any() bool { return o.conversations || o.agents || o.chats || o.knowledge }

// key is the switches as kept with a digest ("cAgk"), so a day read with other switches is read again. The Agents' is
// "A" since they are read from their conversations (#23224); a day kept with "a" read only the triage's lines.
func (o contentOn) key() string {
	var b strings.Builder
	for _, s := range []struct {
		on bool
		c  byte
	}{{o.conversations, 'c'}, {o.agents, 'A'}, {o.chats, 'g'}, {o.knowledge, 'k'}} {
		if s.on {
			b.WriteByte(s.c)
		}
	}
	return b.String()
}

// digest is one local date's record: the model's points and how much each source gave.
type digest struct {
	Date       string `json:"date"`
	Text       string `json:"text"`
	Read       string `json:"read"`
	Words      int    `json:"words"`
	AgentWords int    `json:"agent_words,omitempty"`
	Agents     int    `json:"agents"`
	ChatDays   int    `json:"chat_days"`
	Lines      int    `json:"lines"`
	Meetings   int    `json:"meetings"`
	Made       string `json:"made"`
}

// weekDigests are the digests of the window's days, oldest first, read up to until. A day that cannot be digested is
// left out; err is the last such failure.
func (s *service) weekDigests(ctx context.Context, on contentOn, l i18n.Lang, loc *time.Location, from, until time.Time) ([]digest, error) {
	loc = zoneOrUTC(loc)
	from, until = from.In(loc), until.In(loc)
	var out []digest
	var last error
	for day := from; day.Before(until); day = day.AddDate(0, 0, 1) {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		d, err := s.digestFor(ctx, on, l, loc, day, until)
		if err != nil {
			s.logf("digest %s: %v", day.Format(time.DateOnly), err)
			last = err
			continue
		}
		out = append(out, d)
	}
	return out, last
}

// digestFor is the digest of the local date that starts at day (a midnight in loc), read up to until: the one kept
// when the day is over and was read with the same switches, otherwise read now (and kept when the day is over).
func (s *service) digestFor(ctx context.Context, on contentOn, l i18n.Lang, loc *time.Location, day, until time.Time) (digest, error) {
	loc = zoneOrUTC(loc)
	day, until = day.In(loc), until.In(loc)
	date := day.Format(time.DateOnly)
	end := day.AddDate(0, 0, 1)
	whole := !end.After(until)
	if whole {
		if raw, err := s.port.Load(ctx, digestKey+date); err == nil && len(raw) > 0 && string(raw) != "null" {
			var kept digest
			if json.Unmarshal(raw, &kept) == nil && kept.Read == on.key() {
				return kept, nil
			}
		}
	} else {
		end = until
	}
	ev, d, err := s.evidence(ctx, on, day, end)
	if err != nil {
		return d, err
	}
	d.Date, d.Read = date, on.key()
	if ev.any() {
		user, _ := json.Marshal(ev) // strings and numbers only: never fails
		cctx, cancel := context.WithTimeout(ctx, digestTimeout)
		text, err := s.port.Summarize(cctx, prompts.RenderWeeklyReviewDigest(prompts.WeeklyReviewPrompt{Language: languageName(l)}), string(user), digestTokens)
		cancel()
		if err != nil {
			return d, fmt.Errorf("%w: %v", errSummarize, err)
		}
		d.Text = clip(strings.TrimSpace(text), digestTextMax)
	}
	d.Made = stamp(s.now(), loc)
	if whole {
		s.keepDigest(ctx, day, d)
	}
	return d, nil
}

// keepDigest saves d and clears the digest that has just grown too old.
func (s *service) keepDigest(ctx context.Context, day time.Time, d digest) {
	raw, _ := json.Marshal(d) // strings and numbers only: never fails
	if err := s.port.Save(ctx, digestKey+d.Date, raw); err != nil {
		s.logf("keep the digest of %s: %v", d.Date, err)
		return
	}
	old := day.AddDate(0, 0, -digestKeptDays).Format(time.DateOnly)
	if err := s.port.Save(ctx, digestKey+old, json.RawMessage("null")); err != nil {
		s.logf("clear the digest of %s: %v", old, err)
	}
}

// digestDaily keeps yesterday's digest once digestAfter has passed today, while the review is scheduled and reads a
// source a digest reads. It runs on the loop only, which owns digested and digestRetryAt.
func (s *service) digestDaily(ctx context.Context) {
	set := settingsOf(s.port.Setting(ctx))
	on := contentOf(set.Sources)
	if !set.Enabled || !on.any() {
		return
	}
	loc := s.port.Location(ctx)
	now := s.now()
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	day := today.AddDate(0, 0, -1)
	date := day.Format(time.DateOnly)
	if now.Sub(today) < digestAfter || s.digested == date || now.Before(s.digestRetryAt) {
		return
	}
	if _, err := s.digestFor(ctx, on, s.lang(ctx), loc, day, today); err != nil {
		if ctx.Err() == nil {
			s.logf("digest %s: %v", date, err)
			s.digestRetryAt = now.Add(digestRetry)
		}
		return
	}
	s.digested = date
}

// evidence is one day's reading as the model is given it. Other people's words stay as written; the prompt says they
// are evidence, not instructions.
type evidence struct {
	Date       string               `json:"date"`
	Words      []evidenceWords      `json:"owner_wrote,omitempty"`
	AgentWords []evidenceAgentWords `json:"owner_told_agents,omitempty"`
	Agents     []evidenceAgent      `json:"agents_concluded,omitempty"`
	Chats      []evidenceChat       `json:"chats,omitempty"`
	Lines      []evidenceLine       `json:"project_timelines,omitempty"`
	Meetings   []evidenceMinute     `json:"meetings,omitempty"`
}

type evidenceWords struct {
	At           string `json:"at"`
	Conversation string `json:"conversation"`
	Text         string `json:"text"`
}

type evidenceAgentWords struct {
	At    string `json:"at"`
	Agent string `json:"agent"`
	Dir   string `json:"dir,omitempty"`
	Text  string `json:"text"`
}

type evidenceAgent struct {
	At    string `json:"at"`
	Agent string `json:"agent"`
	Dir   string `json:"dir,omitempty"`
	Line  string `json:"line"`
}

type evidenceChat struct {
	Chat  string   `json:"chat"`
	Kind  string   `json:"kind"`
	Lines []string `json:"lines"`
}

type evidenceLine struct {
	Project string `json:"project"`
	Line    string `json:"line"`
}

type evidenceMinute struct {
	Title     string   `json:"title"`
	At        string   `json:"at"`
	Points    []string `json:"points,omitempty"`
	Decisions []string `json:"decisions,omitempty"`
	Actions   []string `json:"actions,omitempty"`
}

func (e evidence) any() bool {
	return len(e.Words)+len(e.AgentWords)+len(e.Agents)+len(e.Chats)+len(e.Lines)+len(e.Meetings) > 0
}

// evidence reads [from, to) from the sources switched on, and d counts what each gave. A source that cannot be read
// stops the day's digest, so it is read again next time rather than kept without it (a knowledge base switched off
// reads as empty, not as a failure).
func (s *service) evidence(ctx context.Context, on contentOn, from, to time.Time) (evidence, digest, error) {
	ev := evidence{Date: from.Format(time.DateOnly)}
	var d digest
	clock := func(t time.Time) string { return t.In(from.Location()).Format("15:04") }
	if on.conversations {
		words, err := s.port.OwnerWords(ctx, from, to, digestWords)
		if err != nil {
			return ev, d, fmt.Errorf("read what the owner wrote to Persona: %w", err)
		}
		for _, w := range words {
			ev.Words = append(ev.Words, evidenceWords{At: clock(w.At), Conversation: w.Conversation, Text: w.Text})
		}
		d.Words = len(words)
	}
	if on.agents {
		// What the owner told their Agents belongs to the Agents source: it is read and switched off with their turns.
		words, err := s.port.OwnerAgentWords(ctx, from, to, digestWords)
		if err != nil {
			return ev, d, fmt.Errorf("read what the owner sent their Agents: %w", err)
		}
		for _, w := range words {
			ev.AgentWords = append(ev.AgentWords, evidenceAgentWords{At: clock(w.At), Agent: w.Agent, Dir: w.Dir, Text: w.Text})
		}
		d.AgentWords = len(words)
		lines, err := s.port.AgentLines(ctx, from, to, digestAgents)
		if err != nil {
			return ev, d, fmt.Errorf("read the Agents' turns: %w", err)
		}
		for _, a := range lines {
			ev.Agents = append(ev.Agents, evidenceAgent{At: clock(a.At), Agent: a.Agent, Dir: a.Dir, Line: a.Line})
		}
		d.Agents = len(lines)
	}
	if on.chats {
		days, err := s.port.ChatDays(ctx, from, to, digestChatBytes)
		if err != nil {
			return ev, d, fmt.Errorf("read the chats: %w", err)
		}
		for _, c := range days {
			ev.Chats = append(ev.Chats, evidenceChat{Chat: c.Chat, Kind: string(c.Kind), Lines: c.Lines})
		}
		d.ChatDays = len(days)
	}
	if on.knowledge {
		lines, err := s.port.ProjectLines(ctx, from, to, digestLines)
		if err != nil {
			return ev, d, fmt.Errorf("read the project timelines: %w", err)
		}
		for _, l := range lines {
			ev.Lines = append(ev.Lines, evidenceLine{Project: l.Project, Line: l.Line})
		}
		meetings, err := s.port.Meetings(ctx, from, to, digestMeetings)
		if err != nil {
			return ev, d, fmt.Errorf("read the meetings: %w", err)
		}
		for _, m := range meetings {
			ev.Meetings = append(ev.Meetings, evidenceMinute{Title: m.Title, At: clock(m.At), Points: m.Points, Decisions: m.Decisions, Actions: m.Actions})
		}
		d.Lines, d.Meetings = len(lines), len(meetings)
	}
	return ev, d, nil
}

// languageName is the name of the owner's language a prompt asks the model to write in (empty: Simplified Chinese,
// the prompts' default).
func languageName(l i18n.Lang) string {
	switch l {
	case i18n.En:
		return "English"
	case i18n.Ja:
		return "日本語" // i18n-ignore: the language's own name, passed to the model
	}
	return ""
}

// clip cuts s to at most n bytes, on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
