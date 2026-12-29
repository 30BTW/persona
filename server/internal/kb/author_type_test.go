package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type authorTypeTestSource struct{}

func (authorTypeTestSource) Name() string { return "github" }
func (authorTypeTestSource) Chats(context.Context, int) ([]SourceChat, error) {
	return nil, nil
}
func (authorTypeTestSource) Messages(context.Context, SourceChat, string, int) ([]SourceMessage, string, bool, error) {
	return nil, "", false, nil
}
func (authorTypeTestSource) Download(context.Context, string, string) error { return nil }

func TestAuthorTypePersistsThroughReceiptsAndFailsClosed(t *testing.T) {
	e := testEngine(t, nil)
	sc := SourceChat{ID: "example-org/example-repo#42", Name: "Release checklist", Kind: "pr"}
	day := "2026-05-01"
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	msgs := []SourceMessage{
		{ID: "c1", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Mine: true, Type: "TEXT", Text: "Human comment", At: base.Add(time.Minute)},
		{ID: "c2", SenderID: "ci[bot]", SenderName: "ci[bot]", AuthorType: kbwire.SourceAuthorBot, Type: "TEXT", Text: "Bot comment", At: base.Add(2 * time.Minute)},
		{ID: "c3", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorApp, Type: "TEXT", Text: "App comment", At: base.Add(3 * time.Minute)},
		{ID: "c4", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorAgentOnBehalf, Mine: true, Type: "TEXT", Text: "Connector cannot forge agent_on_behalf", At: base.Add(4 * time.Minute)},
		{ID: "c5", SenderID: "mystery", SenderName: "mystery", AuthorType: "", Type: "TEXT", Text: "Unknown author stays omitted", At: base.Add(5 * time.Minute)},
		// Ambiguous identical lines in the same minute must fail closed.
		{ID: "c6", SenderID: "bob", SenderName: "bob", AuthorType: kbwire.SourceAuthorHuman, Type: "TEXT", Text: "Duplicate text", At: base.Add(6 * time.Minute)},
		{ID: "c7", SenderID: "bob", SenderName: "bob", AuthorType: kbwire.SourceAuthorBot, Type: "TEXT", Text: "Duplicate text", At: base.Add(6*time.Minute + 10*time.Second)},
	}
	if n, err := e.Ingest(context.Background(), authorTypeTestSource{}, sc, msgs); err != nil || n != len(msgs) {
		t.Fatalf("Ingest = (%d, %v), want (%d, nil)", n, err, len(msgs))
	}

	chatID := ChatID("github", sc.ID)
	want := []kbwire.SourceAuthorType{
		kbwire.SourceAuthorHuman,
		kbwire.SourceAuthorBot,
		kbwire.SourceAuthorApp,
		"", // forged agent_on_behalf dropped
		"", // unknown omitted
		"", // ambiguous fail closed
		"", // ambiguous fail closed
	}

	// Both Day (without sent.read) and DayWithIdentity (with sent.read) must return the same verified author_type values.
	dayMsgs, _, _, err := e.Day(chatID, day)
	if err != nil {
		t.Fatalf("Day: %v", err)
	}
	if len(dayMsgs) != len(want) {
		t.Fatalf("Day count = %d, want %d", len(dayMsgs), len(want))
	}
	for i, w := range want {
		if dayMsgs[i].AuthorType != w {
			t.Errorf("Day[%d] (%q) author_type = %q, want %q", i, dayMsgs[i].Text, dayMsgs[i].AuthorType, w)
		}
	}

	// Verify reaction refresh preserves author_type on the receipt line.
	rxUpdate := SourceMessage{
		ID:               "c1",
		SenderID:         "alice",
		SenderName:       "alice",
		Type:             "TEXT",
		Text:             "Human comment",
		At:               base.Add(time.Minute),
		Reactions:        []history.SourceReaction{{Key: "thumbs_up", Count: 1, Mine: true}},
		ReactionsUpdated: true,
	}
	if _, err := e.Ingest(context.Background(), authorTypeTestSource{}, sc, []SourceMessage{rxUpdate}); err != nil {
		t.Fatalf("Ingest reaction update: %v", err)
	}

	idMsgs, _, _, identity, err := e.DayWithIdentity(chatID, day)
	if err != nil {
		t.Fatalf("DayWithIdentity: %v", err)
	}
	for i, w := range want {
		if idMsgs[i].AuthorType != w {
			t.Errorf("DayWithIdentity[%d] (%q) author_type = %q, want %q", i, idMsgs[i].Text, idMsgs[i].AuthorType, w)
		}
	}
	if identity.Messages[idMsgs[0].N].AuthorType != kbwire.SourceAuthorHuman {
		t.Errorf("identity[0].AuthorType = %q, want human", identity.Messages[idMsgs[0].N].AuthorType)
	}

	// Omitted author_type must not serialize as an empty string in JSON.
	raw, err := json.Marshal(idMsgs[4])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["author_type"]; present {
		t.Fatalf("omitted author_type leaked into JSON: %s", raw)
	}
}

func TestAuthorTypeReceiptsLogReplayReloadAndCache(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st, Owner: "我", Logf: func(string, ...any) {}} // i18n-ignore: archive owner label
	zone := st.Zone()
	base := time.Date(2026, 5, 3, 10, 0, 0, 0, zone)
	day := base.Format("2006-01-02")
	sc := SourceChat{ID: "example-org/example-repo#77", Name: "Delta log test", Kind: "pr"}

	// Batch 1 creates baseline .receipts.json.
	if _, err := e.Ingest(context.Background(), authorTypeTestSource{}, sc, []SourceMessage{
		{ID: "c1", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Mine: true, Type: "TEXT", Text: "Baseline human", At: base},
	}); err != nil {
		t.Fatalf("Ingest batch 1: %v", err)
	}
	// Batch 2 appends to .receipts.log delta.
	if _, err := e.Ingest(context.Background(), authorTypeTestSource{}, sc, []SourceMessage{
		{ID: "c2", SenderID: "bot[bot]", SenderName: "bot[bot]", AuthorType: kbwire.SourceAuthorBot, Type: "TEXT", Text: "Delta bot", At: base.Add(time.Minute)},
		{ID: "c3", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorApp, Mine: true, Type: "TEXT", Text: "Delta app", At: base.Add(2 * time.Minute)},
	}); err != nil {
		t.Fatalf("Ingest batch 2: %v", err)
	}

	// Reopen a fresh store & engine from disk to verify cold .receipts.log replay and receiptCache reuse.
	reopenedSt, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened := &Engine{Store: reopenedSt, Owner: "我", Logf: func(string, ...any) {}} // i18n-ignore: archive owner label
	chatID := ChatID("github", sc.ID)
	want := []kbwire.SourceAuthorType{kbwire.SourceAuthorHuman, kbwire.SourceAuthorBot, kbwire.SourceAuthorApp}

	msgs, _, _, err := reopened.Day(chatID, day)
	if err != nil {
		t.Fatalf("Day after reload: %v", err)
	}
	if len(msgs) != len(want) {
		t.Fatalf("Day count = %d, want %d", len(msgs), len(want))
	}
	for i, w := range want {
		if msgs[i].AuthorType != w {
			t.Errorf("Day[%d] AuthorType = %q, want %q", i, msgs[i].AuthorType, w)
		}
	}
	readsAfterFirst := reopenedSt.receiptsCache.baseReads.Load()

	// Second Day and DayWithIdentity calls must hit receiptCache with zero additional base disk reads.
	if _, _, _, err := reopened.Day(chatID, day); err != nil {
		t.Fatalf("second Day: %v", err)
	}
	idMsgs, _, _, _, err := reopened.DayWithIdentity(chatID, day)
	if err != nil {
		t.Fatalf("DayWithIdentity after reload: %v", err)
	}
	if gotReads := reopenedSt.receiptsCache.baseReads.Load(); gotReads != readsAfterFirst {
		t.Fatalf("receiptCache bypassed: baseReads grew from %d to %d", readsAfterFirst, gotReads)
	}
	for i, w := range want {
		if idMsgs[i].AuthorType != w {
			t.Errorf("DayWithIdentity[%d] AuthorType = %q, want %q", i, idMsgs[i].AuthorType, w)
		}
	}
}

func TestAuthorTypeConcurrentIngestAndDay(t *testing.T) {
	e := testEngine(t, nil)
	zone := e.Store.Zone()
	base := time.Date(2026, 5, 4, 10, 0, 0, 0, zone)
	day := base.Format("2006-01-02")
	sc := SourceChat{ID: "example-org/example-repo#88", Name: "Race test", Kind: "pr"}
	chatID := ChatID("github", sc.ID)

	if _, err := e.Ingest(context.Background(), authorTypeTestSource{}, sc, []SourceMessage{
		{ID: "c0", SenderID: "alice", SenderName: "alice", AuthorType: kbwire.SourceAuthorHuman, Type: "TEXT", Text: "Seed comment", At: base},
	}); err != nil {
		t.Fatalf("seed Ingest: %v", err)
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 1; i <= 10; i++ {
			_, err := e.Ingest(context.Background(), authorTypeTestSource{}, sc, []SourceMessage{
				{
					ID:         fmt.Sprintf("c%d", i),
					SenderID:   "ci[bot]",
					SenderName: "ci[bot]",
					AuthorType: kbwire.SourceAuthorBot,
					Type:       "TEXT",
					Text:       fmt.Sprintf("Bot check %d", i),
					At:         base.Add(time.Duration(i) * time.Minute),
				},
			})
			if err != nil {
				t.Errorf("concurrent Ingest %d: %v", i, err)
			}
		}
	})
	for range 4 {
		wg.Go(func() {
			for range 20 {
				msgs, _, _, err := e.Day(chatID, day)
				if err != nil {
					t.Errorf("concurrent Day: %v", err)
					return
				}
				if len(msgs) == 0 || msgs[0].AuthorType != kbwire.SourceAuthorHuman {
					t.Errorf("concurrent Day seed author_type lost: %+v", msgs)
					return
				}
				idMsgs, _, _, _, err := e.DayWithIdentity(chatID, day)
				if err != nil {
					t.Errorf("concurrent DayWithIdentity: %v", err)
					return
				}
				if len(idMsgs) == 0 || idMsgs[0].AuthorType != kbwire.SourceAuthorHuman {
					t.Errorf("concurrent DayWithIdentity seed author_type lost: %+v", idMsgs)
					return
				}
			}
		})
	}
	wg.Wait()
}

type larkSyncAuthorSource struct{}

func (larkSyncAuthorSource) Name() string                                     { return "larksync" }
func (larkSyncAuthorSource) Chats(context.Context, int) ([]SourceChat, error) { return nil, nil }
func (larkSyncAuthorSource) Download(context.Context, string, string) error   { return nil }
func (larkSyncAuthorSource) Messages(context.Context, SourceChat, string, int) ([]SourceMessage, string, bool, error) {
	return nil, "", false, nil
}

func TestAlignGatewayRenamePreservesAuthorType(t *testing.T) {
	e := testEngine(t, nil)
	zone := e.Store.Zone()
	base := time.Date(2026, 5, 5, 11, 0, 0, 0, zone)
	day := base.Format("2006-01-02")
	sc := SourceChat{ID: "oc_rename_author", Name: "Rename test", Kind: "group"}

	if _, err := e.Ingest(context.Background(), larkSyncAuthorSource{}, sc, []SourceMessage{
		{ID: "m1", SenderID: "u_bot", SenderName: "", AuthorType: kbwire.SourceAuthorBot, Type: "TEXT", Text: "Automated alert body", At: base},
		{ID: "m2", SenderID: "u_bob", SenderName: "", AuthorType: kbwire.SourceAuthorHuman, Type: "TEXT", Text: "Human message body", At: base.Add(time.Minute)},
	}); err != nil {
		t.Fatalf("Ingest unknown senders: %v", err)
	}

	repairs := []SourceMessage{
		{ID: "m1", SenderID: "u_bot", SenderName: "BuildBot", AuthorType: kbwire.SourceAuthorBot, Type: "TEXT", Text: "Automated alert body", At: base},
		{ID: "m2", SenderID: "u_bob", SenderName: "Bob", AuthorType: kbwire.SourceAuthorHuman, Type: "TEXT", Text: "Human message body", At: base.Add(time.Minute)},
	}
	if err := e.repairLarkSyncSenders(larkSyncAuthorSource{}, sc, time.Time{}, repairs); err != nil {
		t.Fatalf("repairLarkSyncSenders: %v", err)
	}

	chatID := ChatID("larksync", sc.ID)
	msgs, _, _, err := e.Day(chatID, day)
	if err != nil {
		t.Fatalf("Day after rename: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("Day count = %d, want 2", len(msgs))
	}
	if msgs[0].AuthorType != kbwire.SourceAuthorBot || msgs[1].AuthorType != kbwire.SourceAuthorHuman {
		t.Fatalf("rename dropped AuthorType: got [%q, %q], want [bot, human]", msgs[0].AuthorType, msgs[1].AuthorType)
	}
}
