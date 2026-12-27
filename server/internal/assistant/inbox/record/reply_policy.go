package record

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
)

func ReplyPolicySourceUnion(groups ...[]string) []string {
	return inboxsend.ReplyPolicySourceUnion(groups...)
}

func ReplyPolicySourceSet(it *InboxItem) []string {
	if it == nil {
		return nil
	}
	sources := []string{it.Source}
	sources = append(sources, it.ReplyContentSources...)
	for _, ref := range it.MergedFrom {
		sources = append(sources, ref.Source)
	}
	return ReplyPolicySourceUnion(sources)
}

// ReplyPolicyContentVersion covers the exact text the classifier saw, not only the latest source version. Merges can
// append a restricted member's context without changing Last, so Last alone is not an authorization version.
// ReplyPolicyContextTruncated also recognizes rows clipped before ReplyContextTruncated existed. A still-merged row at
// the clipping cap cannot prove that its retained prefix was complete; fail closed and persist the boundary on new writes.
func ReplyPolicyContextTruncated(it *InboxItem) bool {
	if it == nil {
		return false
	}
	// A mail snippet is not its body. Even after BodyOf catches up, readMailBody retains at most 3000 characters; a
	// prefix at that boundary cannot authorize text that was never presented to the classifier.
	mailIncomplete := it.Mail != nil && (it.BodyOf != it.Last ||
		it.MailBodyTruncated != nil && *it.MailBodyTruncated ||
		it.MailBodyTruncated == nil && utf8.RuneCountInString(it.Context) >= 3000)
	return it.ReplyContextTruncated || mailIncomplete || len(it.MergedFrom) > 0 && utf8.RuneCountInString(it.Context) >= MergeCtxMax
}

func ReplyPolicyContentVersion(it *InboxItem) string {
	if it == nil {
		return ""
	}
	version := strconv.Itoa(len(it.Last)) + "\x00" + it.Last + "\x00" + it.Context
	sources := ReplyPolicySourceSet(it)
	truncated := ReplyPolicyContextTruncated(it)
	if len(sources) > 1 || truncated {
		// A clipped append can leave Last and Context byte-for-byte unchanged. Use a separate domain and length-prefix
		// both text fields: Context itself may contain the source/truncation marker bytes, so suffixing the legacy form
		// would let an ordinary item collide with a different merged authorization state.
		version = "reply-policy-merged\x00" + strconv.Itoa(len(it.Last)) + "\x00" + it.Last + "\x00" + strconv.Itoa(len(it.Context)) + "\x00" + it.Context
		version += "\x00sources\x00" + strconv.Itoa(len(sources))
		for _, source := range sources {
			version += "\x00" + strconv.Itoa(len(source)) + "\x00" + source
		}
		version += "\x00truncated\x00" + strconv.FormatBool(truncated)
	}
	// The compiled policy also binds title, sender, preview and the physical reply target. Keep the legacy merged-source
	// domain above and add these fields as a length-unambiguous JSON suffix, so both authorization models invalidate
	// every content or target change covered by their respective assertions.
	payload := struct {
		ID, Source, Kind, Last, Title, Sender, Preview, Context, Target string
	}{
		ID: it.ID, Source: it.Source, Kind: it.Kind, Last: it.Last, Title: it.Title,
		Sender: it.Sender, Preview: it.Preview, Context: it.Context, Target: SuggestionReplyTarget(it),
	}
	raw, _ := json.Marshal(payload)
	version += "\x00compiled-fields\x00" + string(raw)
	sum := sha256.Sum256([]byte(version))
	return hex.EncodeToString(sum[:])
}

// InboxReplyPolicySnapshot records a server-side reply-policy decision for one content version and policy revision.
// Persisted in InboxItem / InboxSuggestion JSON; stripped from listed client copies.
type InboxReplyPolicySnapshot struct {
	Category       string    `json:"category,omitempty"`
	Route          string    `json:"route,omitempty"`
	ContentVersion string    `json:"content_version,omitempty"`
	PolicyRevision string    `json:"policy_revision,omitempty"`
	Reviewed       bool      `json:"reviewed,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	Error          string    `json:"error,omitempty"`
	At             time.Time `json:"at,omitempty"`
}
