package inboxlink

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// Forwards only picks items another person wrote: the owner's name, mail account and self tag, and an explicit sender
// (preferred over an author tag) all mark it as the user's own writing. These rows replace the self-author cases that
// used to run through the root Service tests TestInboxTodoForwardSkipsClosedTodosAndSelfAuthor and
// TestInboxTodoForwardMultiHostMRAndSelfAuthorSemantics.
func TestForwardsSkipsWhatTheOwnerWrote(t *testing.T) {
	items := []*record.InboxItem{
		{ // owner name in the sender
			ID: "github:pr77-self", Source: "github", Kind: "author", Sender: "@alice", Last: "c2",
			Connector: &assistantwire.InboxConnector{URL: "https://github.com/example/repo/pull/77"},
		},
		{ // the owner's own mail account
			ID: "mail:pr77-self", Source: "mail", Kind: record.KindMail, AccountName: "alice@example.com",
			Title: "Re: PR #77", Sender: "Alice <alice@example.com>", Last: "101",
			Mail: &record.InboxMail{AccountID: "m1", From: assistantwire.MailAddress{Name: "Alice", Email: "alice@example.com"}},
		},
		{ // a self connector tag
			ID: "github:pr77-tag", Source: "github", Kind: "author", Sender: "bot-alias", Last: "c3",
			Connector: &assistantwire.InboxConnector{URL: "https://github.com/example/repo/pull/77",
				Tags: []connector.Tag{{Key: "self", Value: "true"}}},
		},
		{ // explicit CI sender wins over an author tag naming the owner: not the owner's writing
			ID: "ext:mr881-ci", Source: "forge", Kind: "mr_ci", Sender: "Forge CI", Last: "ci:881:2",
			Connector: &assistantwire.InboxConnector{
				URL: "https://git.example.com/team/app/merge_requests/881?tab=pipelines#job-9",
				Tags: []connector.Tag{
					{Key: "sender", Value: "Forge CI"},
					{Key: "author", Value: "alice"},
					{Key: "mr_url", Value: "https://git.example.com/team/app/merge_requests/881"},
				}},
		},
		{ // an explicit sender equal to the owner is self-authored even with an author tag
			ID: "ext:mr881-self", Source: "forge", Kind: "mr_comment", Sender: "alice", Last: "comment:881:self",
			Connector: &assistantwire.InboxConnector{
				URL: "https://git.example.com/team/app/merge_requests/881",
				Tags: []connector.Tag{
					{Key: "sender", Value: "alice"},
					{Key: "author", Value: "alice"},
				}},
		},
	}
	b := ledger.New(reachCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range items {
		b.Publish(it.ID, it)
	}
	got := map[string]bool{}
	for _, f := range NewLinker(b).Forwards("Alice", func(Subject) bool { return true }) {
		got[f.Item().ID] = true
	}
	if len(got) != 1 || !got["ext:mr881-ci"] {
		t.Fatalf("Forwards = %v, want only ext:mr881-ci", got)
	}
}

// A CI failure filed from a pull request's status is delivered by the claim on that status. Forwarding it as well would
// tell the Agent twice; a connector's own notification still goes.
func TestForwardsLeaveClaimedCIFailures(t *testing.T) {
	book := ledger.New(nil, nil, nil, nil, nil, nil, nil)
	for _, it := range []*record.InboxItem{
		{ID: "claimed", Kind: "ci_failed", Last: "pr-ci:1"},
		{ID: "notified", Kind: "ci_failed", Last: "2026-01-02T03:04:05Z"},
	} {
		book.Publish(it.ID, it)
	}
	got := NewLinker(book).Forwards("", func(Subject) bool { return true })
	if len(got) != 1 || got[0].Item().ID != "notified" {
		t.Fatalf("%d items go to the task, want the connector's notification alone", len(got))
	}
}
