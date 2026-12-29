package historyadapt

import (
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// Private POST /step v1 over the installed program's existing HTTP slot.
// A round has one live installation and one outstanding page. Each response
// echoes Version and Round and names exactly one operation. Reject mismatched
// versions (update required), unknown fields, stale or foreign references,
// changed authority and operations with fields from another operation.
// References are opaque, local to this round and never checkpointed.
const stepVersion = 1

type stepRequest struct {
	Version int          `json:"version"`
	Round   string       `json:"round"`
	Now     time.Time    `json:"now"`
	Sources []stepSource `json:"sources"`
	Page    *stepPage    `json:"page,omitempty"` // only until commit or end of round
}

type stepSource struct {
	Zone       string                  `json:"zone"` // required IANA name, never Local
	Ref        string                  `json:"ref"`
	ApprovedAt time.Time               `json:"approved_at"` // fixed across waits and restarts
	State      string                  `json:"state,omitempty"`
	Anchors    bool                    `json:"anchors,omitempty"`
	Local      bool                    `json:"local,omitempty"`
	Limit      int                     `json:"limit"`
	Settings   history.KBHistorySource `json:"settings"` // RunLast and DeferChats contain chat refs only
	Chats      []stepChat              `json:"chats"`
	Search     []stepSearch            `json:"search,omitempty"`
}

// Each search boundary belongs to one source, time range and fill mode.
// A resumed round issues new references for the stored cursors.
type stepSearch struct {
	Since   time.Time `json:"since,omitzero"`
	Until   time.Time `json:"until,omitzero"`
	Local   bool      `json:"local,omitempty"`
	Next    string    `json:"next,omitempty"`
	Done    bool      `json:"done,omitempty"`
	Partial bool      `json:"partial,omitempty"`
	Order   string    `json:"order,omitempty"`
}

// Step positions project the existing checkpoint. Kind gives the
// evidence for a center. A reaction never opens a context window.
type stepPositions struct {
	history.PositionState
	Anchors []stepAnchor `json:"anchors,omitempty"`
}

type stepAnchor struct {
	history.PositionAnchor
	Kind string `json:"kind"` // mine, mention or reaction
}

type stepChat struct {
	Requeue      bool             `json:"requeue,omitempty"`
	ModeChanged  bool             `json:"mode_changed,omitempty"`
	Ref          string           `json:"ref"`
	Kind         string           `json:"kind"`
	Estimate     int              `json:"estimate"` // zero when unknown
	Read         int              `json:"read"`
	Interrupted  bool             `json:"interrupted,omitempty"` // paused by stopped or source_stop
	Plan         history.ReadPlan `json:"plan"`
	Cutoff       time.Time        `json:"cutoff,omitzero"`
	State        string           `json:"state,omitempty"`
	Before       string           `json:"before,omitempty"`    // reference to the current backward boundary
	Positions    *stepPositions   `json:"positions,omitempty"` // zero-based relative message positions
	Ring         []stepMessage    `json:"ring,omitempty"`      // buffered messages, newest first
	Older        int              `json:"older,omitempty"`
	OlderMention int              `json:"older_mention,omitempty"`
	RetryAt      time.Time        `json:"retry_at,omitzero"`
	Retries      int              `json:"retries,omitempty"`
	Stalls       int              `json:"stalls,omitempty"`
	ZeroYield    int              `json:"zero_yield,omitempty"`
	RetryLast    int64            `json:"retry_last,omitempty"`
}

type stepMessage struct {
	Kind     string    `json:"kind,omitempty"`     // search hit only, same vocabulary as stepAnchor
	Excluded bool      `json:"excluded,omitempty"` // a full row explicitly fails the mention rule
	Ref      string    `json:"ref"`
	Chat     string    `json:"chat,omitempty"`     // approved chat reference for a source search hit
	Position *int64    `json:"position,omitempty"` // absent for an opaque position
	At       time.Time `json:"at"`
	Mine     bool      `json:"mine,omitempty"`
	Mention  bool      `json:"mention,omitempty"` // effective after exclusions
	Reacted  bool      `json:"reacted,omitempty"` // owner reaction under a mine plan, never a window seed
}

// A positional read carries the exact query that issued this page, including
// position zero. Before and after use exclusive boundaries. Around names the
// requested center, even when it is missing. Both fields are absent on opaque
// reads and source searches. A before page ends when an empty page has
// no older cursor or a nonempty page has no more results. An after page
// ends when there is no newer cursor. Otherwise Edge carries only a numeric
// boundary strictly on the requested side. Around omits End and Edge.
// A response cannot supply its own page evidence.
// A connector error has no rows. Reason holds the normalized code,
// Deferred and Unreadable are false. RetryAfterMS is optional. No raw
// connector text is sent. An advancing empty page clears both Deferred
// and Reason before projection.
type stepPage struct {
	Ref          string        `json:"ref"`
	Chat         string        `json:"chat,omitempty"`   // read
	Source       string        `json:"source,omitempty"` // anchors
	Op           string        `json:"op"`
	Direction    string        `json:"direction,omitempty"` // before, after or around
	Position     *int64        `json:"position,omitempty"`
	End          bool          `json:"end,omitempty"`
	Edge         *int64        `json:"edge,omitempty"`
	Messages     []stepMessage `json:"messages,omitempty"` // oldest first for read, connector order for anchors
	More         bool          `json:"more,omitempty"`
	Next         string        `json:"next,omitempty"` // opaque boundary ref, never a cursor
	Stuck        bool          `json:"stuck,omitempty"`
	Unreadable   bool          `json:"unreadable,omitempty"`
	Deferred     bool          `json:"deferred,omitempty"`
	Reason       string        `json:"reason,omitempty"` // closed code, never connector prose
	Retry        bool          `json:"retry,omitempty"`
	Remaining    int64         `json:"remaining,omitempty"`
	ProvenLo     *int64        `json:"proven_lo,omitempty"`
	ProvenHi     *int64        `json:"proven_hi,omitempty"`
	LocalOnly    bool          `json:"local_only,omitempty"`
	Order        string        `json:"order,omitempty"`
	Stop         bool          `json:"stop,omitempty"`
	RetryAfterMS int64         `json:"retry_after_ms,omitempty"`
}

type stepResponse struct {
	Version int    `json:"version"`
	Round   string `json:"round"`
	Op      string `json:"op"`

	// read and anchors require no pending page and an allowed limit,
	// 0 <= limit <= source limit. read uses an approved chat's exact Before
	// reference (empty on first read), OR a positional query with direction
	// before/after/around and a position within an authorized anchor window
	// or its adjacent exclusive boundary. A positional read cannot advance
	// the backward cursor. anchors uses source instead of chat, an in-scope
	// [since,until] and optional local support. Continue only with the last
	// search Next in that source, window and mode (as before). Only
	// approved hits appear on the page, each with its own chat reference.
	Source    string    `json:"source,omitempty"`
	Chat      string    `json:"chat,omitempty"`
	Limit     int       `json:"limit,omitempty"`
	Before    string    `json:"before,omitempty"`
	Direction string    `json:"direction,omitempty"`
	Position  *int64    `json:"position,omitempty"`
	Since     time.Time `json:"since,omitzero"`
	Until     time.Time `json:"until,omitzero"`
	Local     bool      `json:"local,omitempty"`

	// commit consumes exactly the pending page. For read, partition every
	// message and prior ring ref exactly once. Keep direct matches, prove
	// context from real anchors, buffer only the unresolved edge and drop
	// only exclusions. A reacted message can be kept on its own.
	// For anchors send only page and optionally partial. The host merges
	// actual hits by chat and position and advances the search boundary.
	// Partial abandons a refused or stuck range for backward reading.
	// A refused search committed without Partial retains the parent so
	// the program can request smaller periods. See testdata/step_results.json.
	// Positional commits forbid Finish and require an inclusive Cover
	// except when a removed center leaves no eligible range to cover.
	// The Finish flag is required only on a terminal backward commit.
	// Only the host derives cursors, counts, identity and body.
	Page    string    `json:"page,omitempty"`
	Keep    []string  `json:"keep,omitempty"`
	Context []string  `json:"context,omitempty"`
	Buffer  []string  `json:"buffer,omitempty"`
	Drop    []string  `json:"drop,omitempty"`
	Cover   *[2]int64 `json:"cover,omitempty"`
	Finish  bool      `json:"finish,omitempty"`
	Partial bool      `json:"partial,omitempty"`

	// finish takes only Chat. With no page pending, it closes one positional
	// personal chat (no whole-chat plan or buffered ring) without a read.
	// Completed searches must span Cutoff through ApprovedAt and every
	// in-scope window must be covered. Zero hits require no window.
	//
	// wait echoes the pending Page, if any. A future wake_at delays the
	// chat or source. Without a page, wake_at is required. With a page,
	// omitting wake_at puts the page down. Only the issued page determines
	// the outcome and scope. A productive page cannot be put down.
	// done ends a round with no pending page and changes no chat state.
	UntilWait time.Time `json:"wake_at,omitzero"`
}

// One page (sources shortened to the fields needed for this example):
//
//	{"version":1,"round":"r","now":"2026-01-01T00:00:00Z","sources":[{"ref":"s","zone":"Asia/Shanghai","approved_at":"2026-01-01T00:00:00Z","limit":20,"settings":{},"chats":[{"ref":"c","kind":"dm","estimate":0,"read":0,"plan":{"read":true,"whole":true}}]}]}
//	{"version":1,"round":"r","op":"read","chat":"c","limit":20}
//
// The next request carries the same facts plus this page:
//
//	{"ref":"p","chat":"c","op":"read","messages":[{"ref":"m","at":"2025-12-31T12:00:00Z","mine":true}]}
//	{"version":1,"round":"r","op":"commit","page":"p","keep":["m"],"finish":true}
//
// On success the next request has no page and c.state is "done".

// A positional read and its page. The missing center stays in the query:
//
//  {"version":1,"round":"r","op":"read","chat":"c","direction":"around","position":100}
//  {"ref":"p","op":"read","chat":"c","direction":"around","position":100,"deferred":true,"reason":"history_around_incomplete","proven_lo":98,"proven_hi":102}
//  {"version":1,"round":"r","op":"commit","page":"p","cover":[98,102]}
//
// Directional evidence and the separate completion instruction:
//
//  {"ref":"p","op":"read","chat":"c","direction":"before","position":43,"more":true,"edge":39}
//  {"ref":"q","op":"read","chat":"c","direction":"after","position":42,"end":true}
//  {"version":1,"round":"r","op":"finish","chat":"c"}
//
// A source search, its page, and the commit that saves both chats' hits:
//
//  {"version":1,"round":"r","op":"anchors","source":"s","since":"2025-12-01T00:00:00Z","until":"2026-01-01T00:00:00Z","local":false,"limit":20}
//  {"ref":"p","source":"s","op":"anchors","more":true,"next":"n","order":"desc","messages":[{"ref":"m1","kind":"mine","chat":"a","position":7,"at":"2025-12-31T12:00:00Z","mine":true},{"ref":"m2","kind":"mention","chat":"b","position":3,"at":"2025-12-30T12:00:00Z","mention":true}]}
//  {"version":1,"round":"r","op":"commit","page":"p"}
//
// The source now includes this search entry. Continue with before="n"
// and the same range, or commit a search page with partial=true to stop.
//
//  {"since":"2025-12-01T00:00:00Z","until":"2026-01-01T00:00:00Z","next":"n","order":"desc"}

// A connector error and a decision to put down that page:
//
//  {"ref":"p","chat":"c","op":"read","reason":"permission_denied"}
//  {"version":1,"round":"r","op":"wait","page":"p"}
//
// A refused search and the program's decision to abandon that range:
//
//  {"ref":"p","source":"s","op":"anchors","reason":"cursor_expired"}
//  {"version":1,"round":"r","op":"commit","page":"p","partial":true}
