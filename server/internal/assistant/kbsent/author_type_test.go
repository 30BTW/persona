package kbsent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGitHubAuthorTypeAgentOnBehalfRequiresPlatformLedger(t *testing.T) {
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	chat := &kb.Chat{Source: "github", SourceID: "example-org/example-repo#42"}

	messages := []kb.DayMessage{
		{N: 1, Text: "12:00 alice: Model posted this comment", AuthorType: kbwire.SourceAuthorHuman},
		{N: 2, Text: "12:01 alice: Model posted this review", AuthorType: kbwire.SourceAuthorHuman},
		{N: 3, Text: "12:02 alice: Owner posted manually via inbox", AuthorType: kbwire.SourceAuthorHuman},
		{N: 4, Text: "12:03 alice: Owner posted directly on GitHub", AuthorType: kbwire.SourceAuthorHuman},
		{N: 5, Text: "12:04 ci-bot[bot]: CI checks green", AuthorType: kbwire.SourceAuthorBot},
		{N: 6, Text: "12:05 release-app: Automated release note", AuthorType: kbwire.SourceAuthorApp},
		{N: 7, Text: "12:06 legacy-user: Old record without author_type", AuthorType: ""},
	}
	lines := []kbSentLine{
		{message: &messages[0], identity: kb.MessageIdentity{Ref: "c101", Mine: true, AuthorType: kbwire.SourceAuthorHuman}, minute: at, body: kbSentText("Model posted this comment"), mine: true},
		{message: &messages[1], identity: kb.MessageIdentity{Ref: "r202", Mine: true, AuthorType: kbwire.SourceAuthorHuman}, minute: at.Add(time.Minute), body: kbSentText("Model posted this review"), mine: true},
		{message: &messages[2], identity: kb.MessageIdentity{Ref: "c103", Mine: true, AuthorType: kbwire.SourceAuthorHuman}, minute: at.Add(2 * time.Minute), body: kbSentText("Owner posted manually via inbox"), mine: true},
		{message: &messages[3], identity: kb.MessageIdentity{Ref: "c104", Mine: true, AuthorType: kbwire.SourceAuthorHuman}, minute: at.Add(3 * time.Minute), body: kbSentText("Owner posted directly on GitHub"), mine: true},
		{message: &messages[4], identity: kb.MessageIdentity{Ref: "c105", Mine: false, AuthorType: kbwire.SourceAuthorBot}, minute: at.Add(4 * time.Minute), body: kbSentText("CI checks green"), mine: false},
		{message: &messages[5], identity: kb.MessageIdentity{Ref: "c106", Mine: false, AuthorType: kbwire.SourceAuthorApp}, minute: at.Add(5 * time.Minute), body: kbSentText("Automated release note"), mine: false},
		{message: &messages[6], identity: kb.MessageIdentity{Ref: "c107", Mine: false}, minute: at.Add(6 * time.Minute), body: kbSentText("Old record without author_type"), mine: false},
	}

	rows := []connectorwire.SentAsUser{
		{
			ID: 11, At: at.Add(5 * time.Second), Connector: "github", Action: "github_comment",
			Target: json.RawMessage(`{"chat":"example-org/example-repo#42"}`), MessageRef: "101",
			Text: "Model posted this comment", Authored: proto.SentAuthoredModel,
		},
		{
			ID: 12, At: at.Add(65 * time.Second), Connector: "github", Action: "github_review",
			Target: json.RawMessage(`{"chat":"example-org/example-repo#42"}`), MessageRef: "202",
			Text: "Model posted this review", Authored: proto.SentAuthoredModel,
		},
		{
			ID: 13, At: at.Add(125 * time.Second), Connector: "github", Action: "github_comment",
			Target: json.RawMessage(`{"chat":"example-org/example-repo#42"}`), MessageRef: "103",
			Text: "Owner posted manually via inbox", Authored: proto.SentAuthoredOwner,
		},
	}

	kbMarkSent(lines, chat, rows)

	want := []kbwire.SourceAuthorType{
		kbwire.SourceAuthorAgentOnBehalf, // model-authored github_comment in platform ledger
		kbwire.SourceAuthorAgentOnBehalf, // model-authored github_review in platform ledger
		kbwire.SourceAuthorHuman,         // user-authored manual send is NOT agent_on_behalf
		kbwire.SourceAuthorHuman,         // no ledger record stays human
		kbwire.SourceAuthorBot,           // bot stays bot
		kbwire.SourceAuthorApp,           // app stays app
		"",                               // legacy record without metadata stays empty
	}
	for i, w := range want {
		if messages[i].AuthorType != w {
			t.Errorf("messages[%d] (%q) AuthorType = %q, want %q", i, messages[i].Text, messages[i].AuthorType, w)
		}
	}
	if messages[0].SentBy != "assistant" || messages[1].SentBy != "assistant" {
		t.Fatalf("expected SentBy=assistant for agent_on_behalf rows, got %q and %q", messages[0].SentBy, messages[1].SentBy)
	}
	if messages[2].SentBy != "" || messages[3].SentBy != "" {
		t.Fatalf("unexpected SentBy for human rows: %q and %q", messages[2].SentBy, messages[3].SentBy)
	}
}

type fakeGitHubKBSource struct{}

func (fakeGitHubKBSource) Name() string                                        { return "github" }
func (fakeGitHubKBSource) Chats(context.Context, int) ([]kb.SourceChat, error) { return nil, nil }
func (fakeGitHubKBSource) Download(context.Context, string, string) error      { return nil }
func (fakeGitHubKBSource) Messages(context.Context, kb.SourceChat, string, int) ([]kb.SourceMessage, string, bool, error) {
	return nil, "", false, nil
}

type fakeKBSentStore struct {
	rows []connectorwire.SentAsUser
}

func (f fakeKBSentStore) SentAsUsersForArchive(_ context.Context, connector string, from, to time.Time) ([]connectorwire.SentAsUser, error) {
	var out []connectorwire.SentAsUser
	for _, r := range f.rows {
		if r.Connector == connector && !r.At.Before(from) && !r.At.After(to) {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestKBSentDayEndToEndEditsReviewFallbackAndUnavailableLedger(t *testing.T) {
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, Owner: "我", Logf: func(string, ...any) {}} // i18n-ignore: archive owner label
	zone := st.Zone()
	base := time.Date(2026, 5, 2, 12, 0, 0, 0, zone)
	day := base.Format("2006-01-02")
	sc := kb.SourceChat{ID: "example-org/example-repo#99", Name: "PR 99", Kind: "pr"}

	msgs := []kb.SourceMessage{
		{ID: "c101", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Mine: true, Type: "TEXT", Text: "Initial model comment", At: base},
		{ID: "c101-edit-1777723260000000000", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Mine: true, Type: "TEXT", Text: "[edit:c101] Edited model comment", At: base.Add(time.Minute)},
		{ID: "c109-edit-1777723320000000000", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Mine: true, Type: "TEXT", Text: "[edit:c109] Cross-day edited comment without ledger row", At: base.Add(2 * time.Minute)},
		{ID: "r205", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Mine: true, Type: "TEXT", Text: "（review）批准了：Ship it after CI", At: base.Add(3 * time.Minute)}, // i18n-ignore: existing GitHub review archive format
		{ID: "c110", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Mine: true, Type: "TEXT", Text: "Owner direct comment", At: base.Add(4 * time.Minute)},
		{ID: "c111", SenderID: "bob", SenderName: "bob", AuthorType: kbwire.SourceAuthorHuman, Mine: false, Type: "TEXT", Text: "Another human comment", At: base.Add(5 * time.Minute)},
		{ID: "c112", SenderID: "ci-bot[bot]", SenderName: "ci-bot[bot]", AuthorType: kbwire.SourceAuthorBot, Mine: false, Type: "TEXT", Text: "Checks passed", At: base.Add(6 * time.Minute)},
		{ID: "c113", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorApp, Mine: true, Type: "TEXT", Text: "App release note", At: base.Add(7 * time.Minute)},
	}
	if n, err := e.Ingest(context.Background(), fakeGitHubKBSource{}, sc, msgs); err != nil || n != len(msgs) {
		t.Fatalf("Ingest = (%d, %v), want (%d, nil)", n, err, len(msgs))
	}

	chatID := assistantwire.KBEntityID(kb.ChatID("github", sc.ID))
	ledger := fakeKBSentStore{
		rows: []connectorwire.SentAsUser{
			{
				ID: 101, At: base.Add(5 * time.Second), Connector: "github", Action: "github_comment",
				Target: json.RawMessage(`{"chat":"example-org/example-repo#99"}`), MessageRef: "101",
				Text: "Initial model comment", Authored: proto.SentAuthoredModel,
			},
			{
				// Missing MessageRef tests PR review text fallback across the archive review prefix.
				ID: 205, At: base.Add(3*time.Minute + 10*time.Second), Connector: "github", Action: "github_review",
				Target: json.RawMessage(`{"chat":"example-org/example-repo#99"}`), MessageRef: "",
				Text: "Ship it after CI", Authored: proto.SentAuthoredModel,
			},
		},
	}

	got, err := Day(context.Background(), ledger, nil, e, assistantwire.KBDayParams{ID: chatID, Day: day})
	if err != nil {
		t.Fatalf("Day(available): %v", err)
	}
	if got.SentOrigin != "available" {
		t.Fatalf("SentOrigin = %q, want available", got.SentOrigin)
	}
	wantAvailable := []kbwire.SourceAuthorType{
		kbwire.SourceAuthorAgentOnBehalf, // c101 exact ledger match
		kbwire.SourceAuthorAgentOnBehalf, // c101-edit-... reconciled via base ref c101
		"",                               // c109-edit-... unverified edit fails closed (never human)
		kbwire.SourceAuthorAgentOnBehalf, // r205 review text fallback stripped review prefix
		kbwire.SourceAuthorHuman,         // c110 owner direct with ledger available
		kbwire.SourceAuthorHuman,         // c111 non-owner human
		kbwire.SourceAuthorBot,           // c112 bot
		kbwire.SourceAuthorApp,           // c113 app
	}
	if len(got.Messages) != len(wantAvailable) {
		t.Fatalf("len(Messages) = %d, want %d", len(got.Messages), len(wantAvailable))
	}
	for i, w := range wantAvailable {
		if got.Messages[i].AuthorType != w {
			t.Errorf("available[%d] (%q) AuthorType = %q, want %q", i, got.Messages[i].Text, got.Messages[i].AuthorType, w)
		}
	}
	if got.Messages[1].SentBy != "assistant" || got.Messages[1].SentLedgerID != 101 {
		t.Fatalf("edited model comment missing ledger marks: %+v", got.Messages[1])
	}
	if got.Messages[3].SentBy != "assistant" || got.Messages[3].SentLedgerID != 205 {
		t.Fatalf("review fallback missing ledger marks: %+v", got.Messages[3])
	}

	// When ledger is unavailable (SentOrigin="unavailable"), owner-account (Mine=true) human rows fail closed
	// to empty so callers never mistake unreconciled agent_on_behalf rows for verified human comments, while
	// non-owner human, bot, and app records remain intact.
	unavail, err := Day(context.Background(), nil, nil, e, assistantwire.KBDayParams{ID: chatID, Day: day})
	if err != nil {
		t.Fatalf("Day(unavailable): %v", err)
	}
	if unavail.SentOrigin != "unavailable" {
		t.Fatalf("SentOrigin = %q, want unavailable", unavail.SentOrigin)
	}
	wantUnavailable := []kbwire.SourceAuthorType{
		"",                       // Mine=true human cleared when ledger unavailable
		"",                       // Mine=true edited human cleared
		"",                       // Mine=true edited human cleared
		"",                       // Mine=true human review cleared
		"",                       // Mine=true human cleared
		kbwire.SourceAuthorHuman, // non-owner human stays human
		kbwire.SourceAuthorBot,   // bot stays bot
		kbwire.SourceAuthorApp,   // app stays app
	}
	for i, w := range wantUnavailable {
		if unavail.Messages[i].AuthorType != w {
			t.Errorf("unavailable[%d] (%q) AuthorType = %q, want %q", i, unavail.Messages[i].Text, unavail.Messages[i].AuthorType, w)
		}
	}
}
