package larkcli

import "github.com/nwverse/persona/server/extensions/lark/larkcli/internal/wire"

// MinimumVersion is the first lark-cli release whose shortcut JSON contracts this
// adapter accepts. Keep this pinned and raise it only with fixture updates.
const MinimumVersion = "1.0.72"

// What the reads take and return.
type (
	OutputMode           = wire.OutputMode
	ErrorKind            = wire.ErrorKind
	Config               = wire.Config
	DocumentType         = wire.DocumentType
	BotOpenID            = wire.BotOpenID
	AuthStatus           = wire.AuthStatus
	ChatGroupFlag        = wire.ChatGroupFlag
	Chat                 = wire.Chat
	ChatList             = wire.ChatList
	Mention              = wire.Mention
	Sender               = wire.Sender
	Message              = wire.Message
	MessagePage          = wire.MessagePage
	SearchOptions        = wire.SearchOptions
	Document             = wire.Document
	CommentPage          = wire.CommentPage
	Comment              = wire.Comment
	ReplyList            = wire.ReplyList
	Reply                = wire.Reply
	ReplyPage            = wire.ReplyPage
	WikiSpace            = wire.WikiSpace
	WikiSpaceList        = wire.WikiSpaceList
	WikiNode             = wire.WikiNode
	WikiNodeList         = wire.WikiNodeList
	MemberOpenID         = wire.MemberOpenID
	BotAppID             = wire.BotAppID
	MemberChatID         = wire.MemberChatID
	ChatMemberType       = wire.ChatMemberType
	ChatMember           = wire.ChatMember
	ChatMemberTruncation = wire.ChatMemberTruncation
	ChatMembers          = wire.ChatMembers
	OwnedDocument        = wire.OwnedDocument
)

const (
	OutputVersion         = wire.OutputVersion
	OutputAuth            = wire.OutputAuth
	OutputJSON            = wire.OutputJSON
	OutputRaw             = wire.OutputRaw
	KindNotInstalled      = wire.KindNotInstalled
	KindNotLoggedIn       = wire.KindNotLoggedIn
	KindExpired           = wire.KindExpired
	KindStalePageToken    = wire.KindStalePageToken
	KindMissingPermission = wire.KindMissingPermission
	KindRateLimited       = wire.KindRateLimited
	KindTimeout           = wire.KindTimeout
	KindOther             = wire.KindOther
	ChatGroupUnspecified  = wire.ChatGroupUnspecified
	ChatGroupTrue         = wire.ChatGroupTrue
	ChatGroupFalse        = wire.ChatGroupFalse
)
