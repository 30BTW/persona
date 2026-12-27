package wire

import "time"

type (
	// BotID is the bot whose app reads.
	BotID string
	// AccountID is "<cloud>:<tenant>:<open id>".
	AccountID string
	// AppID is the platform's.
	AppID string
)

// SyncAccount is an account the extension reads, as the host set it up at the switch or since. It holds nothing secret:
// the tokens come through the host's refreshes. The host alone writes it, and the extension starts nothing without one.
type SyncAccount struct {
	Key       string    `json:"key"` // the binding's
	BotID     BotID     `json:"bot_id"`
	AccountID AccountID `json:"account_id"`
	Label     string    `json:"label,omitempty"`
	Tier      string    `json:"tier"`
	AppID     AppID     `json:"app_id"`
	Domain    string    `json:"domain,omitempty"` // as App has it
	Enabled   bool      `json:"enabled"`
	// ChatRuns: it reads chats every 15 minutes too, besides the daily run at Hour, local time.
	ChatRuns      bool      `json:"chat_runs,omitempty"`
	Hour          int       `json:"hour"`
	AuthorizedAt  time.Time `json:"authorized_at"`
	GrantedScopes []string  `json:"granted_scopes,omitempty"`
	// Removed: the owner removed it. The extension drops its cursors; what it read stays.
	Removed bool `json:"removed,omitempty"`
}

// SyncRun is how an account's runs went under one authorization. The extension alone writes it.
type SyncRun struct {
	AuthorizedAt time.Time `json:"authorized_at"`
	State        State     `json:"state"`
	// Full and Chat are the last run of each kind, for who watches the sync's health.
	Full Finished `json:"full,omitzero"`
	Chat Finished `json:"chat,omitzero"`
}

// Finished is what one run said about its account.
type Finished struct {
	At      time.Time `json:"at"`
	Slot    time.Time `json:"slot,omitzero"` // when the daily run was due
	Partial bool      `json:"partial,omitempty"`
	Report  Report    `json:"report"`
}
