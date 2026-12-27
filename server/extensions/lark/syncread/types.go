package syncread

import (
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
)

type (
	App                  = wire.App
	Binding              = wire.Binding
	Attachment           = wire.Attachment
	Message              = wire.Message
	Doc                  = wire.Doc
	SourceRef            = wire.SourceRef
	ResourceError        = wire.ResourceError
	Result               = wire.Result
	Index                = wire.Index
	IndexRecord          = wire.IndexRecord
	NameResolveRequest   = wire.NameResolveRequest
	NameResolveResult    = wire.NameResolveResult
	OpenID               = wire.OpenID
	ChatID               = wire.ChatID
	LinkObjType          = wire.LinkObjType
	PendingLinkCandidate = wire.PendingLinkCandidate
	Error                = wire.Error
	ErrorKind            = wire.ErrorKind
	AppID                = wire.AppID
	MessageID            = wire.MessageID
	RecordKind           = wire.RecordKind
)

// ErrTooLarge is an attachment over the caller's limit.
var ErrTooLarge = errors.New("lark download: too large")

// The values a caller names (see wire for what each means).
const (
	ModeFull                  = wire.ModeFull
	ModeIM                    = wire.ModeIM
	TierFull                  = wire.TierFull
	ConnectorID               = wire.ConnectorID
	KeyMessage                = wire.KeyMessage
	KeyDoc                    = wire.KeyDoc
	KeyMinute                 = wire.KeyMinute
	ResIM                     = wire.ResIM
	ResSearch                 = wire.ResSearch
	ResDocSearch              = wire.ResDocSearch
	ResMinuteSearch           = wire.ResMinuteSearch
	PendingLinksCursor        = wire.PendingLinksCursor
	SenderNamesCursor         = wire.SenderNamesCursor
	SenderNamesProgressCursor = wire.SenderNamesProgressCursor
	ErrKindAuth               = wire.ErrKindAuth
	ErrKindInvalidGrant       = wire.ErrKindInvalidGrant
	ErrKindScope              = wire.ErrKindScope
	ErrKindRateLimited        = wire.ErrKindRateLimited
	ErrKindTransient          = wire.ErrKindTransient
	ErrKindUnreadable         = wire.ErrKindUnreadable
	ErrKindOther              = wire.ErrKindOther
	LinkObjWiki               = wire.LinkObjWiki
	TierDocs                  = wire.TierDocs
	DecideNewer               = wire.DecideNewer
	DecideSame                = wire.DecideSame
	SignalMentions            = wire.SignalMentions
	SignalAuthored            = wire.SignalAuthored
	SignalViewed              = wire.SignalViewed
)

// CanonicalSignals is a document's signals as the knowledge base keeps them.
func CanonicalSignals(in []string) []string { return wire.CanonicalSignals(in) }

// What a caller reads from a run's cursors and errors.
const (
	ChatResourceStem = chatResourceStem // a chat's cursor is this and its id
	ScopeGapResource = scopeGapResource // prefixes a ResourceError that IsScopeGap
)

// DocSearchProgress is the document and minutes searches' cursor.
type DocSearchProgress = docSearchProgress

// IsScopeGap reports a missing scope for one kind of document, not a reader's failure.
func IsScopeGap(e ResourceError) bool { return isScopeGap(e) }

// MovedCursors are the cursors of res to save: those of a resource that failed stay where they were.
func MovedCursors(res Result) map[string]string {
	out := map[string]string{}
	for k, v := range res.Cursors {
		if !slices.ContainsFunc(res.Errors, func(e ResourceError) bool { return e.Resource == k }) {
			out[k] = v
		}
	}
	return out
}

// Decide and MergeSources are the rules an index has to merge its records by.
func Decide(old IndexRecord, ok bool, revision int64, bodyHash string) string {
	return wire.Decide(old, ok, revision, bodyHash)
}

func MergeSources(have, add []SourceRef) []SourceRef { return wire.MergeSources(have, add) }

// resolveDomain turns an app's domain ("", "feishu", "lark" or a URL) into the open platform's base URL.
func resolveDomain(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "", "feishu":
		return "https://open.feishu.cn"
	case "lark", "larksuite":
		return "https://open.larksuite.com"
	}
	return strings.TrimRight(strings.TrimSpace(d), "/")
}
