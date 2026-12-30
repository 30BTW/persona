package wire

import (
	"github.com/nwverse/persona/sdk/go/wire"
)

// InboxConfig is what the host decides about the collection.
type InboxConfig struct {
	CLI     string `json:"cli,omitempty"` // empty: lark-cli on PATH
	Profile string `json:"profile,omitempty"`
	Lang    string `json:"lang,omitempty"`
	// Prefer and Gateway settle which source has the Inbox (inboxread.Collector.SetInboxSource).
	Prefer  string `json:"prefer,omitempty"`
	Gateway bool   `json:"gateway,omitempty"`
	// OwnApp is the app of Persona's own bot, whose messages are not new ones.
	OwnApp string `json:"own_app,omitempty"`
	// ExcludeChats and ExcludeDirectChats are the manager's visibility controls. The connector's own are in Options.
	ExcludeChats       []string     `json:"exclude_chats,omitempty"`
	ExcludeDirectChats bool         `json:"exclude_direct_chats,omitempty"`
	OncallSenders      []string     `json:"oncall_senders,omitempty"`
	OncallChats        []string     `json:"oncall_chats,omitempty"`
	Options            InboxOptions `json:"options"`
	PollSeconds        int          `json:"poll_seconds,omitempty"`
	PageLimit          int          `json:"page_limit,omitempty"`
}

// InboxOptions is the complete lark-cli connector settings object. Chat and
// document Inbox settings share one object so options.get/options.set can
// round-trip them without one poller overwriting the other.
type InboxOptions struct {
	ReleaseCardRules   []ReleaseCardRule `json:"release_card_rules,omitempty"`
	InboxAllChats      []string          `json:"inbox_all_chats"`
	OwnerPromiseGroups []string          `json:"owner_promise_groups,omitempty"`
	OwnerPromiseModel  bool              `json:"owner_promise_model,omitempty"`
	// InboxExcludeChats and InboxExcludeDirectChats remove matching chats from AI collection and read tools. Both
	// controls are independent, and their zero values preserve the legacy behavior.
	InboxExcludeChats       []string `json:"inbox_exclude_chats"`
	InboxExcludeDirectChats bool     `json:"inbox_exclude_direct_chats"`
	Documents               []string `json:"documents"`
	WikiSpaces              []string `json:"wiki_spaces"`
	// OwnedAllComments: every comment on a watched document the user owns.
	OwnedAllComments bool `json:"owned_all_comments"`
	// TriageRules: what counts as Needs you / FYI / Collapsed for lark-cli's items, in the user's words.
	TriageRules string `json:"triage_rules"`
}

// ReleaseBotID names an authenticated application sender.
type ReleaseBotID string

// ReleaseBotIDType is the verified sender identity kind: an application ID or an open ID.
type ReleaseBotIDType string

const (
	ReleaseBotIDAppID  ReleaseBotIDType = "app_id"
	ReleaseBotIDOpenID ReleaseBotIDType = "open_id"
)

// ReleaseCardRule is an opt-in, local provider mapping. BotID is an authenticated sender ID, never a display name.
// Path is an absolute path template with exactly one {scope} and {id}, each matching one unescaped segment.
type ReleaseCardRule struct {
	BotID     ReleaseBotID      `json:"bot_id"`
	BotIDType ReleaseBotIDType  `json:"bot_id_type"`
	Host      string            `json:"host"`
	Path      string            `json:"path"`
	Platform  string            `json:"platform"`
	Site      string            `json:"site"`
	Query     map[string]string `json:"query,omitempty"`
}

// KnownThing is a chat thread of the running collection. Excluded says that its chat may not be read now.
type KnownThing struct {
	wire.ConnectorInboxThing
	Excluded bool
}
