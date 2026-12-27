package wire

import "time"

// State is how an account's runs went and when the next ones are due. The hub's built-in sync keeps it in the account's
// binding and the extension in its store, as the same JSON, so it goes along when the sync changes hands.
type State struct {
	Health       string    `json:"health,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
	LastRunAt    time.Time `json:"last_run_at,omitzero"`
	NextRunAt    time.Time `json:"next_run_at,omitzero"`
	LastIMRunAt  time.Time `json:"last_im_run_at,omitzero"`
	NextIMRunAt  time.Time `json:"next_im_run_at,omitzero"`
	LastMessages int       `json:"last_messages,omitempty"`
	LastDocs     int       `json:"last_docs,omitempty"`
	// SkippedScopes are the tier's scopes the last run found refused for one kind of document (sheets, say): those
	// documents wait in the pending-link queue while everything else syncs, so they never set Health; the view lists
	// them among the binding's missing scopes. A run without such a gap or a new authorization clears them.
	SkippedScopes []string `json:"skipped_scopes,omitempty"`
	// UnreadableChats are the chats runs pass over because the platform never hands out their messages (a group in
	// restricted mode): like SkippedScopes they never set Health, and the view lists them. A chat leaves the list when
	// a run reads it (the mode was turned off).
	UnreadableChats []UnreadableChat `json:"unreadable_chats,omitempty"`
	// Failures counts the consecutive failed runs (the circuit).
	Failures int `json:"failures,omitempty"`
	// BackfillVersion and LinksBackfillVersion are the highest one-time repairs completed (NamesVersion, LinksVersion).
	BackfillVersion      int `json:"backfill_version,omitempty"`
	LinksBackfillVersion int `json:"links_backfill_version,omitempty"`
	// NamesRounds counts the sender-name backfill rounds run since the binding last completed one (0 once
	// BackfillVersion reaches NamesVersion); NamesWarning is why the last round stopped short ("" when it did not). A
	// round that stops short degrades naming only and never sets Health.
	NamesRounds  int    `json:"names_rounds,omitempty"`
	NamesWarning string `json:"names_warning,omitempty"`
}

// UnreadableChat is a chat the sync passes over because the platform never hands out its messages.
type UnreadableChat struct {
	ChatID ChatID `json:"chat_id"`
	Name   string `json:"name,omitempty"`
}

// Account is whose run it was and how the owner set it up.
type Account struct {
	Key, Tier     string
	GrantedScopes []string
	Hour          int // of the daily run, local time
}

// Report is what a run says about an account beyond its State, for who watches the sync's health. Failed and Completed
// name resources; StepRun is the run as a whole (its token, its app, the commit).
type Report struct {
	Health    string   `json:"health"` // of this run, which State may not show
	Failed    []string `json:"failed,omitempty"`
	Completed []string `json:"completed,omitempty"`
}

// An account's health, as the settings page shows it.
const (
	HealthOK           = "ok"
	HealthNeedsReauth  = "needs_reauth"  // the refresh token was refused or ran out: authorize again
	HealthRateLimited  = "rate_limited"  // the last run stopped on the platform's rate limit; it goes on next time
	HealthScopeMissing = "scope_missing" // a reader was refused for a missing scope (an admin has not approved it)
	HealthFailing      = "failing"       // the last run failed for another reason
)
