package modapi

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// WeeklyReviewPort is what the weekly-review module (internal/modules/weekly-review, #19125) reads and keeps through
// the core. Every method reads or writes the core's own ledgers; nothing here names the module's pages or rules.
type WeeklyReviewPort interface {
	// Location is the owner's time zone; Lang is the owner's language as an i18n code (zh-Hans, en, ja);
	// AssistantName is what the owner calls the assistant, the review's speaker ("" is Persona).
	Location(ctx context.Context) *time.Location
	Lang(ctx context.Context) string
	AssistantName(ctx context.Context) string

	// Setting is what is stored for the module's setting, assistant.weekly_review (nil: never set). PutSetting
	// stores the owner's own change from a client, already checked by the module (nil: back to the defaults).
	Setting(ctx context.Context) json.RawMessage
	PutSetting(ctx context.Context, raw json.RawMessage) error

	// Load and Save read and keep records by key in the manager's database. Load returns nil for a key never saved.
	Load(ctx context.Context, key string) (json.RawMessage, error)
	Save(ctx context.Context, key string, raw json.RawMessage) error

	// Todos are all of the owner's to-dos and concerns as the manager keeps them, in no particular order.
	Todos(ctx context.Context) ([]WeeklyReviewTodo, error)
	// OwnerMessages are the moments in [from, to) at which the owner wrote to one of Persona's conversations, oldest
	// first. Only the times: no conversation, no text.
	OwnerMessages(ctx context.Context, from, to time.Time) ([]time.Time, error)

	// The day digests' reading (each bounded by limit, oldest first; health is never among them). The knowledge
	// base's sources read as empty while the knowledge base is switched off:
	//
	// OwnerWords are what the owner wrote to Persona's conversations in [from, to), with each conversation's title;
	// the Health space and conversations hidden for health are left out.
	OwnerWords(ctx context.Context, from, to time.Time, limit int) ([]WeeklyReviewWords, error)
	// AgentLines are the Agents' turns that ended in [from, to): each Agent's name, its directory and the one line the
	// turn's triage wrote (what it concluded, or what it waits for).
	AgentLines(ctx context.Context, from, to time.Time, limit int) ([]WeeklyReviewAgentLine, error)
	// OwnerAgentWords are what the owner sent to their Agents from their own app in [from, to), with each Agent's name
	// and directory. Only their own app's sends count (#22076): what another Agent or Persona itself sent an Agent is
	// not the owner's words, and the Agent-message route cannot prove who wrote what it delivers. The Health space and
	// the assistant's own conversations are left out.
	OwnerAgentWords(ctx context.Context, from, to time.Time, limit int) ([]WeeklyReviewAgentWords, error)
	// ChatDays are the knowledge base's chats and mail threads with messages on the local dates [from, to) touches,
	// one entry a chat and date, its lines as written ("HH:MM sender: text"), at most maxBytes in all.
	ChatDays(ctx context.Context, from, to time.Time, maxBytes int) ([]WeeklyReviewChatDay, error)
	// ProjectLines are the knowledge base's project timeline lines dated in [from, to), as written.
	ProjectLines(ctx context.Context, from, to time.Time, limit int) ([]WeeklyReviewLogLine, error)
	// Meetings are the recorded meetings that started in [from, to) and have minutes.
	Meetings(ctx context.Context, from, to time.Time, limit int) ([]WeeklyReviewMeetingDigest, error)
	// Summarize asks the owner's information-processing model once (Settings › Models); its error says when no model
	// is set up or the call failed.
	Summarize(ctx context.Context, system, user string, maxTokens int) (string, error)

	// The review meeting (#19126):
	//
	// QuietHours are the owner's quiet hours for to-dos, as minutes after local midnight (start may be after end: the
	// hours span midnight); ok is false when none are set.
	QuietHours(ctx context.Context) (start, end int, ok bool)
	// BookMeeting puts the meeting on the owner's to-dos: the to-do id moved to at when it is still open, else a new
	// to-do due at with title and notes; it answers the to-do's id. The apps hear of the change at once.
	BookMeeting(ctx context.Context, id wireids.TodoID, title, notes string, at time.Time) (wireids.TodoID, error)
	// CancelMeeting deletes the meeting's to-do; one already gone is no error.
	CancelMeeting(ctx context.Context, id wireids.TodoID) error
	// Push tells the owner's devices, as the assistant's own push. The owner's push settings and quiet hours apply.
	Push(ctx context.Context, p WeeklyReviewPush) error

	// The meeting's call (#19127):
	//
	// CallMeeting rings the owner's iPhone now for the review meeting, through the urgent calls' ring but under the
	// meeting's own rules: the owner booked the time, so it needs no rule or quote, is not counted toward the urgent
	// calls' daily limit, rings once and pushes nothing when nobody answers (the module does). It does not ring inside
	// the urgent calls' quiet hours or while another call rings or is on. The call talks in a conversation of its own
	// that holds the review (Brief is its first message): the same one for every call about the same Review.
	CallMeeting(ctx context.Context, c WeeklyReviewCall) (WeeklyReviewCallResult, error)
	// MeetingCall is where the call id stands now: ringing, answered, missed (or declined, or it could not ring) or
	// ended; false when there is no such call.
	MeetingCall(ctx context.Context, id assistantwire.UrgentCallID) (assistantwire.WeeklyReviewMeetingCall, bool, error)
	// FinishMeeting marks the meeting's to-do done once the meeting was held; one done or gone already is no error.
	FinishMeeting(ctx context.Context, id wireids.TodoID) error
}

const WeeklyReviewIndexKey = "index"

func WeeklyReviewRecordKey(id assistantwire.WeeklyReviewID) string { return "review." + string(id) }

var weeklyReviewIDPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9]{4}-W(0[1-9]|[1-4][0-9]|5[0-3])$`)
})

// ValidWeeklyReviewID recognizes the stored ISO week keys.
func ValidWeeklyReviewID(id assistantwire.WeeklyReviewID) bool {
	return weeklyReviewIDPattern().MatchString(string(id))
}

// ReadWeeklyReviewList reads the existing index, including the empty list on a store with no reviews.
func ReadWeeklyReviewList(ctx context.Context, load func(context.Context, string) (json.RawMessage, error)) (assistantwire.WeeklyReviewList, error) {
	var list assistantwire.WeeklyReviewList
	if err := readWeeklyReviewRecord(ctx, load, WeeklyReviewIndexKey, &list); err != nil {
		return list, err
	}
	if list.Reviews == nil {
		list.Reviews = []assistantwire.WeeklyReviewSummary{}
	}
	return list, nil
}

// ReadWeeklyReview reads the saved pages without computing meeting offers.
func ReadWeeklyReview(ctx context.Context, load func(context.Context, string) (json.RawMessage, error), id assistantwire.WeeklyReviewID) (assistantwire.WeeklyReview, bool, error) {
	var review *assistantwire.WeeklyReview
	if err := readWeeklyReviewRecord(ctx, load, WeeklyReviewRecordKey(id), &review); err != nil || review == nil {
		return assistantwire.WeeklyReview{}, false, err
	}
	return *review, true, nil
}

func readWeeklyReviewRecord[T any](ctx context.Context, load func(context.Context, string) (json.RawMessage, error), key string, out *T) error {
	raw, err := load(ctx, key)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return err
	}
	return json.Unmarshal(raw, out)
}

// WeeklyReviewPush is one push about a review.
type WeeklyReviewPush struct {
	// Title and Body are in the owner's language.
	Title, Body string
	// Link is the app page a tap opens (assistantwire.Notification.Link).
	Link string
	// Key names the news: a push with the key of one sent a moment ago is not sent again.
	Key string
	// Alert makes a sound (the meeting's time has come, its call was missed); without it the push waits quietly.
	Alert bool
}

// WeeklyReviewCall is a review meeting's call, as the module asks for it.
type WeeklyReviewCall struct {
	Review assistantwire.WeeklyReviewID
	// Title is the call's name, a few words the lock screen may show.
	Title string
	// Topic names the call's conversation; Brief is its first message: the review as the call walks through it.
	Topic, Brief string
}

// WeeklyReviewCallResult is what came of CallMeeting: the call that rings, or none.
type WeeklyReviewCallResult struct {
	// ID is the call ringing; "" when none does.
	ID assistantwire.UrgentCallID
	// Quiet: none rings because it is inside the owner's quiet hours for calls (otherwise another call was on, or no
	// iPhone could take it).
	Quiet bool
}

// WeeklyReviewWords is one message the owner wrote to Persona.
type WeeklyReviewWords struct {
	At           time.Time
	Conversation string
	Text         string
}

// WeeklyReviewAgentWords is one message the owner sent to an Agent from their own app.
type WeeklyReviewAgentWords struct {
	At    time.Time
	Agent string
	Dir   string
	Text  string
}

// WeeklyReviewAgentLine is one Agent turn's conclusion.
type WeeklyReviewAgentLine struct {
	At    time.Time
	Agent string
	Dir   string
	Line  string
}

// WeeklyReviewChatKind is whether a knowledge-base chat is a chat (from any connector) or a mail thread.
type WeeklyReviewChatKind string

const (
	WeeklyReviewChatKindChat WeeklyReviewChatKind = "chat"
	WeeklyReviewChatKindMail WeeklyReviewChatKind = "mail"
)

// WeeklyReviewChatDay is one chat's messages of one local date (YYYY-MM-DD).
type WeeklyReviewChatDay struct {
	Chat  string
	Kind  WeeklyReviewChatKind
	Date  string
	Lines []string
}

// WeeklyReviewLogLine is one line of a project's timeline ("- YYYY-MM-DD HH:MM · source · line").
type WeeklyReviewLogLine struct {
	Project string
	Line    string
}

// WeeklyReviewMeetingDigest is one recorded meeting's minutes, in short: the domain port DTO the digest
// module reads through WeeklyReviewPort.Meetings. It is not the generated wire contract
// assistantwire.WeeklyReviewMeeting (the offered review meeting with state/slots).
type WeeklyReviewMeetingDigest struct {
	Title     string
	At        time.Time
	Points    []string
	Decisions []string
	Actions   []string
}

// WeeklyReviewTodoState is where a to-do stands for a review.
type WeeklyReviewTodoState string

const (
	WeeklyReviewTodoOpen      WeeklyReviewTodoState = "open"
	WeeklyReviewTodoDone      WeeklyReviewTodoState = "done"
	WeeklyReviewTodoCancelled WeeklyReviewTodoState = "cancelled"
)

// WeeklyReviewTodo is one to-do as a review reads it: Title is the owner's words as written, Project the
// knowledge-base project's slug ("" for none), Updated the last time anything about it changed, Closed when it was
// done or cancelled (zero while open), Due the moment it is due (zero when it has none, or only a day). A to-do whose
// Agent never started counts as open until the owner closes it.
type WeeklyReviewTodo struct {
	ID      wireids.TodoID
	Title   string
	Project string
	State   WeeklyReviewTodoState
	Created time.Time
	Updated time.Time
	Closed  time.Time
	Due     time.Time
}
