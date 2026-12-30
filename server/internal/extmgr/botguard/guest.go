package botguard

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// What someone who is not the owner may ask the bot in a group (docs/extensions/bots.md "Group access for teammates").
// The rules are the same whoever provides the bot. Only ids are kept, never the words.
const (
	GuestReplyFor    = 30 * time.Minute // a reply later than this is refused
	GuestQuestionMax = 2000             // runes
	GuestNoteEvery   = 10 * time.Minute // one rate-limit note per chat
	GuestAsksKeep    = 20               // recent refused requests

	guestSourcesKeep    = 300
	guestSourcesKeepFor = 24 * time.Hour   // the daily cap reads them
	guestRunningFor     = 10 * time.Minute // an unfinished turn counts as running, and its thread as busy
	guestPerSenderHour  = 10
	guestPerDay         = 200
	guestRunning        = 3
)

// The reasons GuestRefused gives.
const (
	GuestTaken = "taken" // the message came before
	GuestBusy  = "busy"  // its conversation still answers
)

// VisitorMessage is a visitor's message as a channel's program hands it over: a mention in a group, whose ids agree.
func VisitorMessage(raw json.RawMessage) (m wire.ChannelMessage, ok bool) {
	if json.Unmarshal(raw, &m) != nil || m.Guest == nil {
		return m, false
	}
	g := m.Guest
	return m, g.Version == 2 && g.Trigger == "mention" && g.SenderID != "" && m.ID != "" && g.RequestID == m.ID &&
		m.ChatID != "" && g.ChatID == m.ChatID && (m.ChatKind == "group" || m.ChatKind == "topic")
}

// GuestQuestion says whether text is a question for the assistant (every command stays the owner's), and whether it is
// too long to take.
func GuestQuestion(text string) (question, tooLong bool) {
	question = text != "" && !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "／") // i18n-ignore: the full-width slash
	return question, utf8.RuneCountInString(text) > GuestQuestionMax
}

// GuestSource is what is kept of m, asked by its visitor at now. Its conversation is the thread, else the root, else the
// message itself.
func GuestSource(id string, m wire.ChannelMessage, now time.Time) assistantwire.FeishuGuestSource {
	src := assistantwire.FeishuGuestSource{ID: assistantwire.FeishuGuestID(id), ChatID: assistantwire.FeishuChatID(m.ChatID), MessageID: assistantwire.ChatMessageID(m.ID), Conv: m.ID, InThread: m.TopicID != "",
		Sender: assistantwire.FeishuOpenID(m.Guest.SenderID), At: now}
	if src.InThread {
		src.Conv = m.TopicID
	} else if m.TopicRoot != "" {
		src.Conv = m.TopicRoot
	}
	return src
}

// GuestRefused says why src may not run now: GuestTaken, GuestBusy, chat (the chat's hour, perChat), sender (the sender's
// hour), day (the day) or running (too many at once). "" when it may.
func GuestRefused(list []assistantwire.FeishuGuestSource, src assistantwire.FeishuGuestSource, perChat int) string {
	busy, hourly, senderHour, day, running := false, 0, 0, 0, 0
	for _, g := range list {
		if g.MessageID == src.MessageID {
			return GuestTaken
		}
		age := src.At.Sub(g.At)
		if g.ChatID == src.ChatID && age < time.Hour {
			hourly++
		}
		if g.Sender == src.Sender && age < time.Hour {
			senderHour++
		}
		if age < guestSourcesKeepFor {
			day++
		}
		if g.Ended == "" && age < guestRunningFor {
			running++
			busy = busy || g.ChatID == src.ChatID && g.Conv == src.Conv
		}
	}
	switch {
	case busy:
		return GuestBusy
	case hourly >= perChat:
		return "chat"
	case senderHour >= guestPerSenderHour:
		return "sender"
	case day >= guestPerDay:
		return "day"
	case running >= guestRunning:
		return "running"
	}
	return ""
}

// GuestRecent is list without the sources that are over a day old.
func GuestRecent(list []assistantwire.FeishuGuestSource, now time.Time) []assistantwire.FeishuGuestSource {
	return slices.DeleteFunc(slices.Clone(list), func(s assistantwire.FeishuGuestSource) bool { return now.Sub(s.At) > guestSourcesKeepFor })
}

// GuestKept is list with src, without the sources that are over a day old or too many.
func GuestKept(list []assistantwire.FeishuGuestSource, src assistantwire.FeishuGuestSource) []assistantwire.FeishuGuestSource {
	out := append(GuestRecent(list, src.At), src)
	return out[max(0, len(out)-guestSourcesKeep):]
}

// GuestAsked is asks with a refused request of openID in chatID, once for each of the two, the newest last.
func GuestAsked(asks []assistantwire.FeishuGroupRequest, openID, chatID string, now time.Time) []assistantwire.FeishuGroupRequest {
	if openID == "" || chatID == "" {
		return asks
	}
	ask := assistantwire.FeishuGroupRequest{OpenID: assistantwire.FeishuOpenID(openID), ChatID: assistantwire.FeishuChatID(chatID), At: now.Unix()}
	asks = slices.DeleteFunc(asks, func(a assistantwire.FeishuGroupRequest) bool { return a.OpenID == ask.OpenID && a.ChatID == ask.ChatID })
	asks = append(asks, ask)
	return asks[max(0, len(asks)-GuestAsksKeep):]
}
