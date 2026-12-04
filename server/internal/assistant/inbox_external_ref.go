package assistant

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func externalNode(kind, id string) assistantwire.ExternalRefNode {
	return inboxview.ExternalNode(kind, id)
}

func (b *inboxBook) setConnectorExternalPath(it *InboxItem, thing connector.InboxThing) {
	b.srcMu.RLock()
	via := b.vias[it.Source].connector
	b.srcMu.RUnlock()
	setInboxExternalPath(it, via, thing)
}

func setInboxExternalPath(it *InboxItem, via string, thing connector.InboxThing) {
	var ref assistantwire.ExternalRef
	provider := it.Source
	// A recipe that retains a provider's own inbox envelope can report the
	// same object as its direct connector. Recipe-generated rows have their own source.
	thread, subscription := strings.CutPrefix(thing.Thread, "sub:"+it.Source+":")
	if !subscription && via != "" {
		provider = via
	}
	switch {
	case it.Mail != nil:
		ref = assistantwire.ExternalRef{Provider: "mail", Channel: assistantwire.ExternalChannelID(it.Mail.AccountID),
			Container: externalNode("mailbox", it.Mail.Mailbox), Item: externalNode("thread", it.Mail.Thread)}
	case it.Lark != nil || provider == "lark" || provider == "feishu" || provider == "larkcli":
		var feed string
		var account int
		if it.Lark != nil {
			feed, account = it.Lark.FeedID, it.Lark.AccountID
		}
		ref = inboxview.LarkRef(feed, account, thing)
	case provider == "github":
		ref = githubExternalRef(thing)
	default:
		if provider == "gitlab" {
			ref = inboxview.GitLabRef(thing)
		}
		if ref.Provider == "" && it.Source != inboxPostSource && thread != "" {
			if subscription {
				provider = "subscription"
			}
			ref = assistantwire.ExternalRef{Provider: assistantwire.ExternalProvider(provider),
				Container: externalNode("source", it.Source), Item: externalNode("item", thread)}
		}
	}
	it.ExternalPath, _ = externalbindingadapt.Path(ref)
}

func githubExternalRef(thing connector.InboxThing) assistantwire.ExternalRef {
	return inboxview.GitHubRef(thing)
}

func inboxExternalTag(tags []connector.Tag, key string) string { return inboxview.ThingTag(tags, key) }

// Use stable source event ids when present, with the source cursor as fallback.
// GitHub's notification cursor can hold multiple comments at the same timestamp
// and an account epoch used for reply authorization. Neither is a comment id.
func inboxExternalEventIDs(it *InboxItem) []string {
	if len(it.ExternalPath) == 0 {
		return nil
	}
	last := it.Last
	switch it.ExternalPath[0].Provider {
	case "mail":
		if id := strings.Trim(it.Mail.MessageID, "<> \r\n\t"); id != "" {
			return []string{"message:" + id}
		}
		if last != "" {
			return []string{"uid:" + strconv.FormatUint(uint64(it.Mail.Generation), 10) + ":" + last}
		}
	case "lark":
		if it.Lark != nil && strings.HasPrefix(it.Lark.ReplyTo, "om_") {
			return []string{it.Lark.ReplyTo}
		}
	case "github":
		if cursor, epoch, ok := strings.Cut(last, "#"); ok {
			if _, err := strconv.ParseUint(epoch, 10, 64); err == nil {
				last = cursor
			}
		}
		if raw, ok := strings.CutPrefix(last, "gh-message:"); ok {
			var head struct{ IDs []string }
			if json.Unmarshal([]byte(raw), &head) == nil && len(head.IDs) != 0 {
				slices.Sort(head.IDs)
				return slices.Compact(head.IDs)
			}
		}
		if it.Connector != nil {
			if u, err := url.Parse(it.Connector.URL); err == nil {
				if id := githubExternalCommentID(u.Fragment); id != "" {
					return []string{id}
				}
			}
		}
	}
	if last == "" {
		return nil
	}
	return []string{last}
}

func githubExternalCommentID(fragment string) string {
	for _, part := range []struct{ prefix, kind string }{
		{"issuecomment-", "comment:"}, {"pullrequestreview-", "review:"}, {"discussion_r", "review-comment:"},
	} {
		if raw, ok := strings.CutPrefix(fragment, part.prefix); ok {
			if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id > 0 {
				return part.kind + strconv.FormatUint(id, 10)
			}
		}
	}
	return ""
}
