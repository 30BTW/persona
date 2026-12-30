package inboxcontext

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func FailureNotice(lang i18n.Lang, url, repo, branch, title, head, check, last string, at time.Time) connector.InboxThing {
	label := i18n.T(lang, "assistant-review_conflict.ci_label")
	body := i18n.T(lang, "assistant-review_conflict.ci_body", i18n.Args{"url": url, "head": head, "check": check})
	thread := "ci-pr:" + url
	tags := []connector.Tag{{Key: connector.TagRepo, Value: strings.ToLower(repo), Name: repo}, {Key: connector.TagSender, Value: "persona-ci-monitor", Name: label}}
	if branch != "" {
		thread = "ci:" + repo + "@" + branch
		tags = append(tags, connector.Tag{Key: connector.TagBranch, Value: branch, Name: branch})
	}
	return connector.InboxThing{Thread: thread, Last: "pr-ci:" + last, Kind: "ci_failed", Label: label,
		Title: label + " · " + title, Sender: label, Tags: tags, At: at, URL: url, Preview: body, Context: body,
		HeadOID: connectorwire.ConnectorCommitOID(head), ThreadState: "open", Tier: connector.TierAction, Why: label}
}

// ActivityThread keeps the connector's branch address intact while scoping
// local grouping to the explicit PR. Two base branches can share a head.
func ActivityThread(kind, thread, url string, tags []connector.Tag) string {
	if kind != "ci_failed" {
		return thread
	}
	for _, tag := range tags {
		if tag.Key == connector.TagExternalObject && tag.Value != "" {
			url = tag.Value
			break
		}
	}
	if !strings.Contains(url, "/pull/") {
		return thread
	}
	return thread + "\n" + strings.ToLower(strings.TrimSuffix(url, "/"))
}
