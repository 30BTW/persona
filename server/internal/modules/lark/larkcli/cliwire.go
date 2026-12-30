package larkcli

// What a read answers is the shared library's (extensions/lark/larkcli). The configuration and the errors are the
// core's contract (internal/cliwire, #13404).

import (
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
	"github.com/nwverse/persona/server/internal/cliwire"
)

type (
	AuthStatus           = cli.AuthStatus
	BotAppID             = cli.BotAppID
	Chat                 = cli.Chat
	ChatGroupFlag        = cli.ChatGroupFlag
	ChatList             = cli.ChatList
	ChatMember           = cli.ChatMember
	ChatMembers          = cli.ChatMembers
	ChatMemberTruncation = cli.ChatMemberTruncation
	CommentPage          = cli.CommentPage
	Config               = cliwire.Config
	ConfigInfo           = cliwire.ConfigInfo
	Error                = cliwire.Error
	ErrorKind            = cliwire.ErrorKind
	MemberChatID         = cli.MemberChatID
	MemberOpenID         = cli.MemberOpenID
	Message              = cli.Message
	MessagePage          = cli.MessagePage
	Profile              = cliwire.Profile
	SearchOptions        = cli.SearchOptions
	Sender               = cli.Sender
)

const (
	ChatGroupUnspecified   = cli.ChatGroupUnspecified
	ChatGroupTrue          = cli.ChatGroupTrue
	ChatGroupFalse         = cli.ChatGroupFalse
	KindExpired            = cliwire.KindExpired
	KindMissingPermission  = cliwire.KindMissingPermission
	KindNotInstalled       = cliwire.KindNotInstalled
	KindNotLoggedIn        = cliwire.KindNotLoggedIn
	KindBotNotInChat       = cliwire.KindBotNotInChat
	KindOther              = cliwire.KindOther
	KindRateLimited        = cliwire.KindRateLimited
	KindStalePageToken     = cliwire.KindStalePageToken
	KindTimeout            = cliwire.KindTimeout
	KindUnsupportedVersion = cliwire.KindUnsupportedVersion
	MinimumVersion         = cli.MinimumVersion
	Other                  = cliwire.Other
	Timeout                = cliwire.Timeout
)

var (
	KindOf         = cliwire.KindOf
	ReadAsMeScopes = cliwire.ReadAsMeScopes
)

// cliError is how the runner makes its errors (cliwire.NewError).
var cliError = cliwire.NewError

// The extension classifies the reply. Only the host produces the wire error
// and attaches allowlisted diagnostic fields.
type commandResult = cli.Result

func classifyFailure(result commandResult) *Error {
	diagnostic := cliwire.ParseDiagnostic(result.Stdout(), result.Stderr())
	kind, scopes := cli.ClassifyFailure(result, diagnostic != nil)
	if !kind.Valid() {
		return nil
	}
	return &Error{Kind: ErrorKind(kind.String()), MissingScopes: scopes, Diagnostic: diagnostic}
}
