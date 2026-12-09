package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type dreamStyleLedgerStore struct {
	*inboxMemStore
	mu        sync.Mutex
	rows      []db.SentAsUser
	fail      bool
	spaces    map[string]string
	spacesErr error
}

func (st *dreamStyleLedgerStore) NoteConversationSpaces(_ context.Context, rows []db.ConversationSpace) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.spaces == nil {
		st.spaces = map[string]string{}
	}
	for _, r := range rows {
		st.spaces[r.SessionID] = r.Space
	}
	return nil
}

func (st *dreamStyleLedgerStore) ConversationSpaces(_ context.Context, sessions []string) (map[string]string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.spacesErr != nil {
		return nil, st.spacesErr
	}
	out := make(map[string]string, len(sessions))
	for _, sid := range sessions {
		if sp, ok := st.spaces[sid]; ok {
			out[sid] = sp
		}
	}
	return out, nil
}

func (st *dreamStyleLedgerStore) add(rows ...db.SentAsUser) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.rows = append(st.rows, rows...)
}

func (st *dreamStyleLedgerStore) SentAsUsers(_ context.Context, before int64, limit int, conn string) ([]db.SentAsUser, int64, error) {
	st.mu.Lock()
	fail := st.fail
	rows := slices.Clone(st.rows)
	st.mu.Unlock()
	if fail {
		return nil, 0, errors.New("sent_as_user unavailable")
	}
	if limit < 1 {
		limit = db.SentAsUserDefault
	}
	limit = min(limit, db.SentAsUserMost)
	slices.SortFunc(rows, func(a, b db.SentAsUser) int {
		if a.ID > b.ID {
			return -1
		}
		if a.ID < b.ID {
			return 1
		}
		return 0
	})
	var filtered []db.SentAsUser
	for _, r := range rows {
		if before > 0 && r.ID >= before {
			continue
		}
		if conn != "" && r.Connector != conn {
			continue
		}
		filtered = append(filtered, r)
	}
	var next int64
	if len(filtered) > limit {
		filtered = filtered[:limit]
		next = filtered[limit-1].ID
	}
	return filtered, next, nil
}

type dreamStyleTestEnv struct {
	s      *Service
	f      *fakeHub
	h      *dreamTestHub
	in     *fakeInbox
	st     *dreamStyleLedgerStore
	e      *kb.Engine
	nextID int64
}

func newDreamStyleTestEnv(t *testing.T) *dreamStyleTestEnv {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []Device{{ID: "server", Online: true, Home: "/home/example"}}
	f.sessions["server"] = []proto.Session{{SessionID: "main", Assistant: true, Status: proto.StatusDone}}
	f.hello.Assistant.MemoryDreaming = true
	f.hello.KB = &KBSettings{}
	f.hello.Owner = "Alex"
	f.hello.Locale = "zh-Hans"
	in := newFakeInbox()
	f.inbox = in
	h := &dreamTestHub{fakeHub: f}
	st := &dreamStyleLedgerStore{inboxMemStore: newInboxMemStore()}
	s := withSettings(t, f, New(Options{
		Hub:   h,
		Store: func() Store { return st },
		Logf:  testLogf(t),
		KB:    &knowledge.Options{Dir: t.TempDir()},
	}))
	t.Cleanup(func() {
		waitNeedsYouIdle(t, s)
		s.knowledge.End()
	})
	in.svc = s
	s.inbox.init()
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID, v.MachineID = "main", "server", "server"
	})
	e := kbEng(t, s)
	return &dreamStyleTestEnv{s: s, f: f, h: h, in: in, st: st, e: e}
}

func (env *dreamStyleTestEnv) nextRowID() int64 {
	env.nextID++
	return env.nextID
}

func (env *dreamStyleTestEnv) addEditedCard(id int64, conn, chat, before, after string) db.SentAsUser {
	if id == 0 {
		id = env.nextRowID()
	}
	row := db.SentAsUser{
		ID:         id,
		At:         time.Now().UTC().Add(-time.Hour),
		Connector:  conn,
		Action:     "message_send",
		Text:       after,
		Target:     mustMarshalDreamJSON(map[string]string{"chat": chat, "identity": "user", "connector": conn}),
		Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
		LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": before}),
	}
	env.st.add(row)
	return row
}

func (env *dreamStyleTestEnv) ageCheckedAt(t *testing.T) {
	t.Helper()
	var p memoryDreamStyleProgress
	if _, err := env.st.Setting(context.Background(), memoryDreamStyleKey, &p); err != nil {
		t.Fatal(err)
	}
	p.CheckedAt = time.Now().UTC().Add(-25 * time.Hour)
	if err := env.st.PutSetting(context.Background(), memoryDreamStyleKey, p); err != nil {
		t.Fatal(err)
	}
}

func (env *dreamStyleTestEnv) progress(t *testing.T) memoryDreamStyleProgress {
	t.Helper()
	var p memoryDreamStyleProgress
	if _, err := env.st.Setting(context.Background(), memoryDreamStyleKey, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustMarshalDreamJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func writeDreamStyleCrosswalk(t *testing.T, st *kb.Store, walk map[string]string) {
	t.Helper()
	walkPath := filepath.Join(st.Dir, kb.KindChat, ".crosswalk.json")
	if err := os.MkdirAll(filepath.Dir(walkPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(walkPath, mustMarshalDreamJSON(walk), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryDreamStyleThresholdAndWriteBackChatPersonAndCrosswalk(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	// Seed an existing group chat, a crosswalked lark/larksync pair, an unambiguous Lark Person (no kb.Chat),
	// and an unambiguous mail Person (no kb.Chat).
	groupChatID := kb.ChatID("lark", "f_team")
	if err := env.e.Store.PutChat(&kb.Chat{ID: groupChatID, Source: "lark", SourceID: "f_team", Kind: "group", Name: "Release Chat"}); err != nil {
		t.Fatal(err)
	}
	cwGW := kb.ChatID("lark", "f_cw")
	cwSync := kb.ChatID("larksync", "oc_cw")
	if err := env.e.Store.PutChat(&kb.Chat{ID: cwGW, Source: "lark", SourceID: "f_cw", Kind: "group", Name: "Crosswalk Group"}); err != nil {
		t.Fatal(err)
	}
	if err := env.e.Store.PutChat(&kb.Chat{ID: cwSync, Source: "larksync", SourceID: "oc_cw", Connector: "larksync", Kind: "group", Name: "Crosswalk Group"}); err != nil {
		t.Fatal(err)
	}
	writeDreamStyleCrosswalk(t, env.e.Store, map[string]string{cwSync: cwGW})
	personID := kb.PersonID("lark", "ou_lin")
	if err := env.e.Store.PutPerson(&kb.Person{ID: personID, Source: "lark", SourceID: "ou_lin", Name: "林晨"}); err != nil { // i18n-ignore: test fixture
		t.Fatal(err)
	}
	mailPersonID := kb.PersonID("mail", "alice@example.com")
	if err := env.e.Store.PutPerson(&kb.Person{ID: mailPersonID, Source: "mail", SourceID: "alice@example.com", Name: "Alice"}); err != nil {
		t.Fatal(err)
	}

	env.f.judge = `{"no_change":false,"communication_style":"简短直接，结论先行，不用敬语"}` // i18n-ignore: test fixture

	// 0 edits -> 0 LLM calls.
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 0 {
		t.Fatalf("0 edits triggered %d LLM calls", env.f.judged)
	}

	// 1 edit -> 0 LLM calls.
	env.addEditedCard(10, "lark", "f_team", "您好，我已经帮您确认了进度。", "收到，我看下") // i18n-ignore: test fixture
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 0 {
		t.Fatalf("1 edit triggered %d LLM calls", env.f.judged)
	}

	// 2 edits -> 0 LLM calls.
	env.addEditedCard(20, "lark", "f_team", "好的，麻烦您下午查收一下。", "下午发你") // i18n-ignore: test fixture
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 0 {
		t.Fatalf("2 edits triggered %d LLM calls", env.f.judged)
	}

	// 3rd edit (via node gate proxy RecordNodeSent format, no outcome key) -> triggers 1 LLM call and writes kb.Chat!
	env.st.add(db.SentAsUser{
		ID:         30,
		At:         time.Now().UTC().Add(-10 * time.Minute),
		Connector:  connector.Lark,
		Action:     "POST /conversations/f_team/messages",
		Text:       "行，按这个走", // i18n-ignore: test fixture
		Target:     mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_team/messages", "conversation": "f_team"}),
		Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
		LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "interaction_id": "ix_1", "edited_from": "非常感谢，我们就按照这个方案推进。"}), // i18n-ignore: test fixture
	})
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 1 {
		t.Fatalf("3 edits triggered %d LLM calls, want 1", env.f.judged)
	}
	c, ok := env.e.Store.Chat(groupChatID)
	if !ok || c.CommunicationStyle != "简短直接，结论先行，不用敬语" { // i18n-ignore: test fixture
		t.Fatalf("chat communication_style = %q (ok=%v)", c.CommunicationStyle, ok)
	}
	if len(c.LockedFields) != 0 {
		t.Fatalf("pipeline write locked fields unexpectedly: %+v", c.LockedFields)
	}
	if gotWM := env.progress(t).Entities[kb.KindChat+":"+groupChatID].LastProcessedID; gotWM != 30 {
		t.Fatalf("watermark = %d, want 30", gotWM)
	}

	// Verify chronological ordering inside the prompt (oldest edit 10 -> 20 -> 30) and nonce tags.
	if len(env.f.judgeAsked) != 1 {
		t.Fatalf("judgeAsked = %d, want 1", len(env.f.judgeAsked))
	}
	asked := env.f.judgeAsked[0]
	idx1 := strings.Index(asked, "收到，我看下") // i18n-ignore: test fixture
	idx2 := strings.Index(asked, "下午发你")   // i18n-ignore: test fixture
	idx3 := strings.Index(asked, "行，按这个走") // i18n-ignore: test fixture
	if idx1 < 0 || idx2 <= idx1 || idx3 <= idx2 {
		t.Fatalf("edits were not ordered oldest -> newest:\n%s", asked)
	}
	if !strings.Contains(asked, "<dream-style-diffs-") || !strings.Contains(asked, "<dream-style-before-") || !strings.Contains(asked, "<dream-style-after-") {
		t.Fatalf("prompt missing nonce delimiter tags:\n%s", asked)
	}

	// Crosswalk pair: 2 edits on lark gateway f_cw + 1 edit on larkcli oc_cw combine to trigger once!
	env.ageCheckedAt(t)
	env.addEditedCard(40, "lark", "f_cw", "您好，麻烦看下这个方案。", "看下这个方案")       // i18n-ignore: test fixture
	env.addEditedCard(41, "lark", "f_cw", "好的，我这边尽快同步给您。", "一会同步")        // i18n-ignore: test fixture
	env.addEditedCard(42, "larkcli", "oc_cw", "非常感谢您的支持，辛苦了！", "收到，谢了")   // i18n-ignore: test fixture
	env.f.judge = `{"no_change":false,"communication_style":"口语短句，省去客套"}` // i18n-ignore: test fixture
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 2 {
		t.Fatalf("crosswalk pair judged = %d, want 2", env.f.judged)
	}
	cGW, _ := env.e.Store.Chat(cwGW)
	if cGW.CommunicationStyle != "口语短句，省去客套" { // i18n-ignore: test fixture
		t.Fatalf("crosswalk canonical chat style = %q", cGW.CommunicationStyle)
	}

	// Unambiguous DM ou_* (no kb.Chat) falls back to kb.Person, and unambiguous single-recipient mail falls back to kb.Person.
	env.ageCheckedAt(t)
	env.addEditedCard(50, "larkcli", "ou_lin", "您好，请问今天方便对齐吗？", "今天啥时候方便碰一下") // i18n-ignore: test fixture
	env.addEditedCard(51, "larkcli", "ou_lin", "好的，我已经帮您更新完毕。", "改好了")        // i18n-ignore: test fixture
	env.addEditedCard(52, "lark", "ou_lin", "非常感谢，稍后联系您。", "行，回聊")            // i18n-ignore: test fixture
	for i, pair := range [][2]string{
		{"Dear Alice, please find attached the updated proposal.", "Hi Alice, updated proposal below."},
		{"Thank you very much for your patience and assistance.", "Thanks, on it now."},
		{"Please do not hesitate to reach out if you have any questions.", "Let me know if anything looks off."},
	} {
		env.st.add(db.SentAsUser{
			ID:         int64(60 + i),
			At:         time.Now().UTC().Add(-20 * time.Minute),
			Connector:  "mail",
			Action:     "message_send",
			Text:       pair[1],
			Target:     mustMarshalDreamJSON(map[string]any{"to": []string{"alice@example.com"}, "account_id": "acct1", "identity": "user"}),
			Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
			LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": pair[0]}),
		})
	}
	env.f.judge = `{"no_change":false,"communication_style":"Casual, brief and direct"}`
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 4 {
		t.Fatalf("person fallbacks judged = %d, want 4", env.f.judged)
	}
	pLin, ok := env.e.Store.Person(personID)
	if !ok || pLin.CommunicationStyle != "Casual, brief and direct" {
		t.Fatalf("lark person style = %q (ok=%v)", pLin.CommunicationStyle, ok)
	}
	if sum := env.e.Store.Summary(kb.KindPerson, personID); !strings.Contains(sum, "Casual, brief and direct") {
		t.Fatalf("person summary.md not updated:\n%s", sum)
	}
	pMail, ok := env.e.Store.Person(mailPersonID)
	if !ok || pMail.CommunicationStyle != "Casual, brief and direct" {
		t.Fatalf("mail person style = %q (ok=%v)", pMail.CommunicationStyle, ok)
	}
}

func TestMemoryDreamStyleFilteringRules(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	chatID := kb.ChatID("lark", "f_filter")
	if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_filter", Kind: "group", Name: "Filter Chat"}); err != nil {
		t.Fatal(err)
	}
	env.f.judge = `{"no_change":false,"communication_style":"Direct"}`

	recalledAt := time.Now().UTC().Add(-5 * time.Minute)
	origin := mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"})
	userTarget := mustMarshalDreamJSON(map[string]string{"chat": "f_filter", "identity": "user"})
	botTarget := mustMarshalDreamJSON(map[string]string{"chat": "f_filter", "identity": "bot"})
	noIdentityTarget := mustMarshalDreamJSON(map[string]string{"chat": "f_filter"})

	// Add many rows that MUST ALL be filtered out!
	env.st.add(
		// Non-delivered outcomes
		db.SentAsUser{ID: 1, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "pending", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 2, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "failed_or_unknown", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 3, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "refused", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 4, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "already_delivered", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 5, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "", "edited_from": "您好，已收到"})},
		// Missing outcome on non-node-sent row
		db.SentAsUser{ID: 6, At: time.Now(), Connector: "larkcli", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "您好，已收到"})},
		// Bot identity, bot selected_sender, bot_dm scope, & missing identity (all >= 3 edits must still be isolated)
		db.SentAsUser{ID: 7, At: time.Now(), Connector: "larkcli", Text: "收到", Target: botTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 28, At: time.Now(), Connector: "larkcli", Text: "好滴，这就看下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "selected_sender": "larkcli:bot", "edited_from": "您好，我马上确认"})},                                                                                           // i18n-ignore: test fixture
		db.SentAsUser{ID: 29, At: time.Now(), Connector: "larkcli", Text: "下午同步你", Target: mustMarshalDreamJSON(map[string]string{"chat": "f_filter", "identity": "user", "chat_scope": "bot_dm"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好，下午给您同步"})},                                 // i18n-ignore: test fixture
		db.SentAsUser{ID: 30, At: time.Now(), Connector: connector.Lark, Text: "行，按这个走", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_filter/messages", "conversation": "f_filter", "identity": "bot"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "非常感谢，按此推进"})}, // i18n-ignore: test fixture
		db.SentAsUser{ID: 8, At: time.Now(), Connector: "larkcli", Text: "收到", Target: noIdentityTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好，已收到"})},
		// Non-card kinds & assistant-answered cards
		db.SentAsUser{ID: 9, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "standing_authorization", "outcome": "sent", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 10, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "user_direct", "outcome": "sent", "edited_from": "您好，已收到"})},
		db.SentAsUser{ID: 11, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "answered_by": "assistant", "edited_from": "您好，已收到"})},
		// Recalled message
		db.SentAsUser{ID: 12, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, RecalledAt: &recalledAt, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好，已收到"})},
		// Missing edited_from, identical text, pure whitespace edit
		db.SentAsUser{ID: 13, At: time.Now(), Connector: "lark", Text: "收到，我看下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent"})},
		db.SentAsUser{ID: 14, At: time.Now(), Connector: "lark", Text: "收到，我看下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "收到，我看下"})},
		db.SentAsUser{ID: 15, At: time.Now(), Connector: "lark", Text: "  收到，\n\t我看下  ", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "收到， 我看下"})},
		// Attachment-placeholder-only pseudo-diff & long truncation pseudo-diff
		db.SentAsUser{ID: 16, At: time.Now(), Connector: "lark", Text: "收到 [图片]", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "收到 [附件]"})},
		db.SentAsUser{ID: 17, At: time.Now(), Connector: "lark", Text: strings.Repeat("今天下午三点开会，请大家准时参加，", 35) + "议题如下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": strings.Repeat("今天下午三点开会，请大家准时参加，", 35) + "…"})},
		db.SentAsUser{ID: 18, At: time.Now(), Connector: "lark", Text: "收到，我看下", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "[Message truncated]"})},
		// Raw >= SentTextMost with whitespace collapsing below SentTextMost
		db.SentAsUser{ID: 22, At: time.Now(), Connector: "lark", Text: "Hello team please review the summary below", Target: userTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "Hello team please review the summary" + strings.Repeat("   ", connector.SentTextMost/3) + "…"})},
		// Illegal RecordNodeSent subpaths and mismatched target.conversation vs path segs[1]
		db.SentAsUser{ID: 23, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_filter/reactions", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 24, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_filter/files", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 25, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/*/messages/m1/replies", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 26, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_filter/messages/*/replies", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		db.SentAsUser{ID: 27, At: time.Now(), Connector: connector.Lark, Text: "Short edit", Target: mustMarshalDreamJSON(map[string]string{"method": "POST", "path": "/conversations/f_other/messages/m1/replies", "conversation": "f_filter"}), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "edited_from": "Formal draft"})},
		// Malformed / corrupt JSON fields
		db.SentAsUser{ID: 19, At: time.Now(), Connector: "lark", Text: "收到", Target: json.RawMessage(`{bad`), Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好"})},
		db.SentAsUser{ID: 20, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: json.RawMessage(`{bad`), LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "您好"})},
		db.SentAsUser{ID: 21, At: time.Now(), Connector: "lark", Text: "收到", Target: userTarget, Origin: origin, LetThrough: json.RawMessage(`{bad`)},
	)

	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 0 {
		t.Fatalf("filtered-out rows triggered %d LLM calls, want 0", env.f.judged)
	}
	if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "" {
		t.Fatalf("unexpected communication_style written: %q", c.CommunicationStyle)
	}
}

func TestMemoryDreamStyleIdempotencyMultiEntityWatermarksCapsAndEviction(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	chatA := kb.ChatID("lark", "f_a")
	chatB := kb.ChatID("lark", "f_b")
	for _, c := range []*kb.Chat{
		{ID: chatA, Source: "lark", SourceID: "f_a", Kind: "group", Name: "Chat A"},
		{ID: chatB, Source: "lark", SourceID: "f_b", Kind: "group", Name: "Chat B"},
	} {
		if err := env.e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}

	// Entity A has 3 edits at IDs 10, 20, 50; Entity B has 2 edits at EARLIER IDs 40, 45!
	env.addEditedCard(10, "lark", "f_a", "您好，已经确认。", "确认了")
	env.addEditedCard(20, "lark", "f_a", "好的，麻烦查收。", "发你了")
	env.addEditedCard(40, "lark", "f_b", "您好，请查收文档。", "文档放这了")
	env.addEditedCard(45, "lark", "f_b", "非常感谢您的配合。", "多谢")
	env.addEditedCard(50, "lark", "f_a", "好的，稍后跟进。", "回头看")

	env.f.judge = `{"no_change":false,"communication_style":"极简短句，直接给结论"}` // i18n-ignore: test fixture
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 1 {
		t.Fatalf("run 1 judged = %d, want 1 (only Entity A)", env.f.judged)
	}
	if cA, _ := env.e.Store.Chat(chatA); cA.CommunicationStyle == "" {
		t.Fatal("Entity A was not updated")
	}
	if cB, _ := env.e.Store.Chat(chatB); cB.CommunicationStyle != "" {
		t.Fatalf("Entity B (< 3 edits) unexpectedly updated: %q", cB.CommunicationStyle)
	}
	prog := env.progress(t)
	if prog.Entities[kb.KindChat+":"+chatA].LastProcessedID != 50 {
		t.Fatalf("Entity A watermark = %d, want 50", prog.Entities[kb.KindChat+":"+chatA].LastProcessedID)
	}
	if _, exists := prog.Entities[kb.KindChat+":"+chatB]; exists {
		t.Fatalf("Entity B watermark unexpectedly set: %+v", prog.Entities[kb.KindChat+":"+chatB])
	}

	// Run 2 after 24h with no new edits -> strictly idempotent (0 LLM calls).
	env.ageCheckedAt(t)
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 1 {
		t.Fatalf("idempotent re-run judged = %d, want 1", env.f.judged)
	}

	// Add 3rd edit for Entity B at ID=60: earlier IDs 40 & 45 MUST NOT have been swallowed by Entity A's 50!
	env.addEditedCard(60, "lark", "f_b", "好的，我这边安排一下。", "我来弄")
	env.f.judge = `{"no_change":false,"communication_style":"轻松口语，少用客套"}` // i18n-ignore: test fixture
	env.ageCheckedAt(t)
	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 2 {
		t.Fatalf("Entity B 3rd edit judged = %d, want 2", env.f.judged)
	}
	if cB, _ := env.e.Store.Chat(chatB); cB.CommunicationStyle != "轻松口语，少用客套" { // i18n-ignore: test fixture
		t.Fatalf("Entity B style = %q", cB.CommunicationStyle)
	}
	// Verify prompt for Entity B received all 3 edits (40, 45, 60).
	askedB := env.f.judgeAsked[1]
	for _, want := range []string{"文档放这了", "多谢", "我来弄"} { // i18n-ignore: test fixture
		if !strings.Contains(askedB, want) {
			t.Fatalf("Entity B prompt missing earlier edit %q:\n%s", want, askedB)
		}
	}

	// Verify per-run entity cap (<= 5) and per-entity diff cap (<= 12).
	envCap := newDreamStyleTestEnv(t)
	envCap.f.judge = `{"no_change":false,"communication_style":"Concise bullets"}`
	rowID := int64(100)
	for i := range memoryDreamStyleMaxEntities + 2 {
		fid := fmt.Sprintf("f_cap_%d", i)
		if err := envCap.e.Store.PutChat(&kb.Chat{ID: kb.ChatID("lark", fid), Source: "lark", SourceID: fid, Kind: "group", Name: fid}); err != nil {
			t.Fatal(err)
		}
		nEdits := 3
		if i == 0 {
			nEdits = 15 // > memoryDreamStyleMaxDiffs (12)
		}
		for j := range nEdits {
			rowID++
			envCap.addEditedCard(rowID, "lark", fid, fmt.Sprintf("Formal draft item %d-%d", i, j), fmt.Sprintf("Short edit %d-%d", i, j))
		}
	}
	envCap.s.memoryDreamStyle(ctx)
	if envCap.f.judged != memoryDreamStyleMaxEntities {
		t.Fatalf("per-run entity cap judged = %d, want %d", envCap.f.judged, memoryDreamStyleMaxEntities)
	}
	// Verify the entity with 15 edits received at most 12 diffs (and newest 12: 3..14, not 0..2).
	envCap.ageCheckedAt(t)
	envCap.s.memoryDreamStyle(ctx)
	if envCap.f.judged != memoryDreamStyleMaxEntities+2 {
		t.Fatalf("second run remaining entities judged = %d, want %d", envCap.f.judged, memoryDreamStyleMaxEntities+2)
	}
	found15 := false
	for _, asked := range envCap.f.judgeAsked {
		if strings.Contains(asked, "Short edit 0-14") {
			found15 = true
			if strings.Contains(asked, "Short edit 0-0") || strings.Contains(asked, "Short edit 0-2") {
				t.Fatalf("per-entity diff cap failed to drop oldest edits:\n%s", asked)
			}
			if !strings.Contains(asked, "Short edit 0-3") {
				t.Fatalf("per-entity diff cap missing 12th newest edit:\n%s", asked)
			}
		}
	}
	if !found15 {
		t.Fatal("did not observe distillation prompt for 15-edit entity")
	}

	// Verify watermark map cap is 1024 (> floor(2000/3) = 666) so >512 active in-window entities
	// are NEVER evicted, and out-of-window expired watermarks are evicted before active entries.
	if memoryDreamStyleMaxWatermarks < (memoryDreamStyleMaxPages*db.SentAsUserMost)/memoryDreamStyleMinEdits {
		t.Fatalf("memoryDreamStyleMaxWatermarks (%d) must exceed max active window entities (%d)",
			memoryDreamStyleMaxWatermarks, (memoryDreamStyleMaxPages*db.SentAsUserMost)/memoryDreamStyleMinEdits)
	}
	var p memoryDreamStyleProgress
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cutoff := base.AddDate(0, 0, -memoryDreamStyleLookbackDays)
	const oldestScannedID int64 = 500
	// Seed 600 expired entries (ID < oldestScannedID or UpdatedAt < cutoff) plus 666 active in-window entries (>512).
	for i := range 600 {
		if i < 300 {
			// Out-of-window by ID (< oldestScannedID), even with a newer UpdatedAt!
			setDreamStyleWatermark(&p, fmt.Sprintf("chats:exp_id_%04d", i), int64(i+1), base.Add(24*time.Hour+time.Duration(i)*time.Minute), oldestScannedID, cutoff)
		} else {
			// Out-of-window by UpdatedAt (< cutoff).
			setDreamStyleWatermark(&p, fmt.Sprintf("chats:exp_age_%04d", i), oldestScannedID+int64(i), cutoff.Add(-time.Hour-time.Duration(i)*time.Minute), oldestScannedID, cutoff)
		}
	}
	for i := range 666 {
		setDreamStyleWatermark(&p, fmt.Sprintf("chats:active_%04d", i), oldestScannedID+1000+int64(i), base.Add(time.Duration(i)*time.Minute), oldestScannedID, cutoff)
	}
	if len(p.Entities) != memoryDreamStyleMaxWatermarks {
		t.Fatalf("watermark map len = %d, want %d", len(p.Entities), memoryDreamStyleMaxWatermarks)
	}
	// All 666 active in-window entities must survive without eviction!
	for i := range 666 {
		key := fmt.Sprintf("chats:active_%04d", i)
		if _, ok := p.Entities[key]; !ok {
			t.Fatalf("active in-window entity %s was prematurely evicted", key)
		}
	}
	// Expired entries bore the evictions.
	expiredLeft := 0
	for k := range p.Entities {
		if strings.HasPrefix(k, "chats:exp_") {
			expiredLeft++
		}
	}
	if expiredLeft != memoryDreamStyleMaxWatermarks-666 {
		t.Fatalf("expiredLeft = %d, want %d", expiredLeft, memoryDreamStyleMaxWatermarks-666)
	}
}

func TestMemoryDreamStyleLockNoChangeFailureAndMidFlightAbort(t *testing.T) {
	ctx := t.Context()

	t.Run("user-locked communication_style skips LLM and advances watermark", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_locked")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_locked", Kind: "group", Name: "Locked Chat"}); err != nil {
			t.Fatal(err)
		}
		lockedStyle := "Manual user style"
		if _, err := env.e.Apply(kb.KindChat, chatID, kb.Update{CommunicationStyle: &lockedStyle}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_locked", "Formal draft one", "Casual edit one")
		env.addEditedCard(20, "lark", "f_locked", "Formal draft two", "Casual edit two")
		env.addEditedCard(30, "lark", "f_locked", "Formal draft three", "Casual edit three")
		env.f.judge = `{"no_change":false,"communication_style":"Overwrite attempt"}`

		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 0 {
			t.Fatalf("locked entity called LLM %d times, want 0", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != lockedStyle {
			t.Fatalf("locked style overwritten: %q", c.CommunicationStyle)
		}
		if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 30 {
			t.Fatalf("locked entity watermark = %d, want 30", wm)
		}
	})

	t.Run("concurrent lock during LLM call does not overwrite user style", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_race_lock")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_race_lock", Kind: "group", Name: "Race Chat"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_race_lock", "Formal draft one", "Casual edit one")
		env.addEditedCard(20, "lark", "f_race_lock", "Formal draft two", "Casual edit two")
		env.addEditedCard(30, "lark", "f_race_lock", "Formal draft three", "Casual edit three")
		env.f.judgeBy = func(string) string {
			pinned := "User locked mid-flight"
			if _, err := env.e.Apply(kb.KindChat, chatID, kb.Update{CommunicationStyle: &pinned}); err != nil {
				t.Errorf("concurrent Apply: %v", err)
			}
			return `{"no_change":false,"communication_style":"Stale dream style"}`
		}
		env.s.memoryDreamStyle(ctx)
		if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "User locked mid-flight" {
			t.Fatalf("mid-flight user lock was overwritten: %q", c.CommunicationStyle)
		}
	})

	t.Run("no_change preserves existing communication_style and advances watermark", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_fact")
		if err := env.e.Store.PutChat(&kb.Chat{
			ID:                 chatID,
			Source:             "lark",
			SourceID:           "f_fact",
			Kind:               "group",
			Name:               "Fact Chat",
			CommunicationStyle: "Existing concise tone",
		}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_fact", "Meeting moved to Tuesday", "Meeting moved to Wednesday")
		env.addEditedCard(20, "lark", "f_fact", "Release ships on Thursday", "Release ships on Friday")
		env.addEditedCard(30, "lark", "f_fact", "Owner is Bob", "Owner is Carol")
		env.f.judge = `{"no_change":true,"communication_style":""}`

		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("no_change judged = %d, want 1", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "Existing concise tone" {
			t.Fatalf("no_change altered/cleared existing style: %q", c.CommunicationStyle)
		}
		if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 30 {
			t.Fatalf("no_change did not advance watermark: %d", wm)
		}
		// Next day re-run must not loop on the same factual edits.
		env.ageCheckedAt(t)
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("no_change re-run judged = %d, want 1", env.f.judged)
		}
	})

	t.Run("LLM error leaves watermark unadvanced while CheckedAt throttles retries", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_err")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_err", Kind: "group", Name: "Err Chat"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_err", "Formal draft one", "Casual edit one")
		env.addEditedCard(20, "lark", "f_err", "Formal draft two", "Casual edit two")
		env.addEditedCard(30, "lark", "f_err", "Formal draft three", "Casual edit three")
		env.f.judgeFails = 1
		env.f.judge = `{"no_change":false,"communication_style":"Concise"}`

		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("failed attempt judged = %d, want 1", env.f.judged)
		}
		prog := env.progress(t)
		if prog.CheckedAt.IsZero() {
			t.Fatal("failed attempt did not persist CheckedAt throttle")
		}
		if wm := prog.Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 0 {
			t.Fatalf("failed attempt advanced watermark to %d", wm)
		}
		// Immediate re-run is throttled by CheckedAt (no retry storm).
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("throttled retry judged = %d, want 1", env.f.judged)
		}
		// Next day retries cleanly and succeeds!
		env.ageCheckedAt(t)
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 2 {
			t.Fatalf("next-day retry judged = %d, want 2", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "Concise" {
			t.Fatalf("retry did not write style: %q", c.CommunicationStyle)
		}
		if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 30 {
			t.Fatalf("retry watermark = %d, want 30", wm)
		}
	})

	t.Run("mid-flight memoryDreamCanCommit false aborts KB write and watermark", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_abort")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_abort", Kind: "group", Name: "Abort Chat"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_abort", "Formal draft one", "Casual edit one")
		env.addEditedCard(20, "lark", "f_abort", "Formal draft two", "Casual edit two")
		env.addEditedCard(30, "lark", "f_abort", "Formal draft three", "Casual edit three")
		env.f.judgeBy = func(string) string {
			if _, err := env.s.updateSettings(context.Background(), func(v *Settings) error {
				off := false
				v.MemoryDreaming = &off
				return nil
			}); err != nil {
				t.Errorf("updateSettings: %v", err)
			}
			return `{"no_change":false,"communication_style":"Should not commit"}`
		}
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("judged = %d, want 1", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "" {
			t.Fatalf("mid-flight disable still wrote KB: %q", c.CommunicationStyle)
		}
		if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 0 {
			t.Fatalf("mid-flight disable advanced watermark to %d", wm)
		}
	})
}

func TestMemoryDreamStyleEntityMappingGuardsNoHallucination(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	// Seed a bot chat, a person linked to a bot chat, and a mail person (for multi-recipient mail guard).
	botChatID := kb.ChatID("lark", "f_bot")
	if err := env.e.Store.PutChat(&kb.Chat{ID: botChatID, Source: "lark", SourceID: "f_bot", Kind: "bot", Name: "Helper Bot"}); err != nil {
		t.Fatal(err)
	}
	botPersonID := kb.PersonID("lark", "ou_bot_peer")
	if err := env.e.Store.PutPerson(&kb.Person{ID: botPersonID, Source: "lark", SourceID: "ou_bot_peer", Name: "Bot Peer", Chats: []string{botChatID}}); err != nil {
		t.Fatal(err)
	}
	inboxBotPersonID := kb.PersonID("lark", "ou_inbox_bot")
	if err := env.e.Store.PutPerson(&kb.Person{ID: inboxBotPersonID, Source: "lark", SourceID: "ou_inbox_bot", Name: "Inbox Bot"}); err != nil {
		t.Fatal(err)
	}
	env.s.inbox.mu.Lock()
	env.s.inbox.items["it_bot"] = &InboxItem{
		ID:     "it_bot",
		Source: "lark",
		Kind:   KindBot,
		Lark:   &InboxLark{FeedID: "f_bot_distinct_feed", SenderID: "ou_inbox_bot"},
	}
	env.s.inbox.loaded.Store(true)
	env.s.inbox.mu.Unlock()

	mailPersonID := kb.PersonID("mail", "bob@example.com")
	if err := env.e.Store.PutPerson(&kb.Person{ID: mailPersonID, Source: "mail", SourceID: "bob@example.com", Name: "Bob"}); err != nil {
		t.Fatal(err)
	}

	env.f.judge = `{"no_change":false,"communication_style":"Direct"}`

	// 1. Unknown oc_ group / unknown ou_ person (not in KB) -> never create entities, 0 LLM calls.
	for i := range 3 {
		env.addEditedCard(int64(10+i), "larkcli", "oc_nonexistent", "Formal draft", "Short reply")
		env.addEditedCard(int64(20+i), "larkcli", "ou_nonexistent", "Formal draft", "Short reply")
		// 2. KindBot chat & bot-linked person & KindBot inbox item -> 0 LLM calls.
		env.addEditedCard(int64(30+i), "lark", "f_bot", "Formal draft", "Short reply")
		env.addEditedCard(int64(40+i), "lark", "ou_bot_peer", "Formal draft", "Short reply")
		env.addEditedCard(int64(50+i), "lark", "ou_inbox_bot", "Formal draft", "Short reply")
		// 3. Multi-recipient mail (cc non-empty / 2 recipients) -> never maps to kb.Person!
		env.st.add(db.SentAsUser{
			ID:         int64(60 + i),
			At:         time.Now().UTC(),
			Connector:  "mail",
			Action:     "message_send",
			Text:       "Short reply",
			Target:     mustMarshalDreamJSON(map[string]any{"to": []string{"bob@example.com"}, "cc": []string{"carol@example.com"}, "identity": "user"}),
			Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
			LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "Formal draft"}),
		})
	}

	env.s.memoryDreamStyle(ctx)
	if env.f.judged != 0 {
		t.Fatalf("forbidden entity mappings triggered %d LLM calls, want 0", env.f.judged)
	}
	if _, ok := env.e.Store.Chat(kb.ChatID("larkcli", "oc_nonexistent")); ok {
		t.Fatal("hallucinated kb.Chat was created")
	}
	if _, ok := env.e.Store.Person(kb.PersonID("larkcli", "ou_nonexistent")); ok {
		t.Fatal("hallucinated kb.Person was created")
	}
	if p, _ := env.e.Store.Person(mailPersonID); p.CommunicationStyle != "" {
		t.Fatalf("multi-recipient mail wrote to kb.Person: %q", p.CommunicationStyle)
	}
}

func TestMemoryDreamStylePrivacyVisibilitySensitivityOriginAndOutputValidation(t *testing.T) {
	ctx := t.Context()

	t.Run("visibility chats, direct_chats, persisted quarantine, sensitivity, and corrupt meta fail closed", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		env.f.judge = `{"no_change":false,"communication_style":"Direct concise"}`

		// Group excluded by visCfg.Chats
		gExcl := kb.ChatID("lark", "f_excl")
		// DM excluded by visCfg.DirectChats
		dmChat := kb.ChatID("lark", "f_dm")
		// Group quarantined via persisted InboxItem.VisibilityExcluded
		gQuar := kb.ChatID("lark", "f_quar")
		// Sensitive/health tagged chat
		gHealth := kb.ChatID("lark", "f_health")
		// Chat linked to a sensitive project
		gSensProj := kb.ChatID("lark", "f_sens_proj")
		// DM linked to a sensitive person
		dmSensPeer := kb.ChatID("lark", "f_dm_sens_peer")
		sensPersonID := kb.PersonID("lark", "ou_sens")
		// Clean group chat (control)
		gClean := kb.ChatID("lark", "f_clean")

		if err := env.e.Store.PutProject(&kb.Project{Slug: "health-proj", Name: "Health Proj", Kind: "short", Status: "active", Tagging: kb.Tagging{Tags: []string{"健康"}}}); err != nil { // i18n-ignore: test fixture
			t.Fatal(err)
		}
		if err := env.e.Store.PutPerson(&kb.Person{ID: sensPersonID, Source: "lark", SourceID: "ou_sens", Name: "Doctor", Tagging: kb.Tagging{Tags: []string{"medical"}}}); err != nil {
			t.Fatal(err)
		}
		for _, c := range []*kb.Chat{
			{ID: gExcl, Source: "lark", SourceID: "f_excl", Kind: "group", Name: "Excluded"},
			{ID: dmChat, Source: "lark", SourceID: "f_dm", Kind: "dm", Name: "Private DM"},
			{ID: gQuar, Source: "lark", SourceID: "f_quar", Kind: "group", Name: "Quarantined"},
			{ID: gHealth, Source: "lark", SourceID: "f_health", Kind: "group", Name: "Health Chat", Tagging: kb.Tagging{Tags: []string{"health"}}},
			{ID: gSensProj, Source: "lark", SourceID: "f_sens_proj", Kind: "group", Name: "Proj Chat", Projects: []string{"health-proj"}},
			{ID: dmSensPeer, Source: "lark", SourceID: "f_dm_sens_peer", Kind: "dm", Name: "Sens Peer DM", People: []string{sensPersonID}},
			{ID: gClean, Source: "lark", SourceID: "f_clean", Kind: "group", Name: "Clean Group"},
		} {
			if err := env.e.Store.PutChat(c); err != nil {
				t.Fatal(err)
			}
		}
		// Corrupt meta.json chat
		corruptDir := env.e.Store.Path(kb.KindChat, kb.ChatID("lark", "f_corrupt"))
		if err := os.MkdirAll(corruptDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(corruptDir, "meta.json"), []byte(`{corrupt`), 0o600); err != nil {
			t.Fatal(err)
		}

		env.in.cfg.Visibility = &assistantwire.InboxVisibilityConfig{
			Chats:       []string{"f_excl"},
			DirectChats: true,
		}
		env.s.inbox.mu.Lock()
		env.s.inbox.items["it_quar"] = &InboxItem{
			ID:                 "it_quar",
			Source:             "lark",
			Kind:               KindGroup,
			VisibilityExcluded: true,
			Lark:               &InboxLark{FeedID: "f_quar", IsGroup: true},
		}
		env.s.inbox.loaded.Store(true)
		env.s.inbox.mu.Unlock()

		for idx, feed := range []string{"f_excl", "f_dm", "f_quar", "f_health", "f_sens_proj", "f_dm_sens_peer", "f_corrupt", "f_clean"} {
			for j := range 3 {
				env.addEditedCard(int64(100+idx*10+j), "lark", feed, "Formal draft", "Casual edit")
			}
		}

		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("only gClean should distill; judged = %d, want 1", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(gClean); c.CommunicationStyle != "Direct concise" {
			t.Fatalf("gClean style = %q", c.CommunicationStyle)
		}
		for _, blocked := range []string{gExcl, dmChat, gQuar, gHealth, gSensProj, dmSensPeer} {
			if c, _ := env.e.Store.Chat(blocked); c.CommunicationStyle != "" {
				t.Fatalf("blocked entity %s leaked style: %q", blocked, c.CommunicationStyle)
			}
		}
	})

	t.Run("origin session isolation blocks health space, noted space, justMeNow, completed health todo, guest, and non-owner machine", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		env.f.judge = `{"no_change":false,"communication_style":"Direct"}`
		chatID := kb.ChatID("lark", "f_origin_test")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_origin_test", Kind: "group", Name: "Origin Test"}); err != nil {
			t.Fatal(err)
		}

		// Configure isolated/non-owner origin sessions:
		env.f.sessions["server"] = append(env.f.sessions["server"],
			proto.Session{SessionID: "sess_health", Assistant: true, Space: SpaceHealth, Status: proto.StatusDone},
			proto.Session{SessionID: "sess_justme", Assistant: true, Status: proto.StatusDone},
		)
		// "Just me" is the recording module's: a build without it (persona_core_only) has no such turn to isolate.
		justMe := env.s.rec != nil
		if justMe {
			env.s.justMeSent("server", "sess_justme")
			env.s.justMeStarted("server", "sess_justme", true, false)
			if !env.s.justMeNow("server", "sess_justme") {
				t.Fatal("failed to arm justMeNow on sess_justme")
			}
		}
		env.s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: "sess_noted", Space: SpaceHealth}})
		if err := env.s.guestSet(ctx, "server", "sess_guest", []string{"lark_send"}); err != nil {
			t.Fatal(err)
		}
		// Completed health-space todo referencing sess_todo_health
		doneAt := time.Now().UTC().Add(-2 * time.Hour)
		env.s.todos.mu.Lock()
		env.s.todos.loaded = true
		env.s.todos.todos = map[string]*Todo{
			"todo_health_done": {
				ID:     "todo_health_done",
				Title:  "Health checkup",
				Origin: "sess_health",
				DoneAt: &doneAt,
				Agents: []TodoAgent{{MachineID: "server", SessionID: "sess_todo_health"}},
			},
		}
		env.s.todos.mu.Unlock()

		addWithOrigin := func(id int64, mach, sess string) {
			env.st.add(db.SentAsUser{
				ID:         id,
				At:         time.Now().UTC(),
				Connector:  "lark",
				Action:     "message_send",
				Text:       "Casual edit",
				Target:     mustMarshalDreamJSON(map[string]string{"chat": "f_origin_test", "identity": "user"}),
				Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": mach, "session_id": sess}),
				LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "Formal draft"}),
			})
		}
		for i := range 3 {
			addWithOrigin(int64(10+i), "server", "sess_health")
			addWithOrigin(int64(20+i), "server", "sess_noted")
			if justMe {
				addWithOrigin(int64(30+i), "server", "sess_justme")
			}
			addWithOrigin(int64(40+i), "server", "sess_todo_health")
			addWithOrigin(int64(50+i), "server", "sess_guest")
			addWithOrigin(int64(60+i), "other-machine", "main")
		}

		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 0 {
			t.Fatalf("isolated origins triggered %d LLM calls, want 0", env.f.judged)
		}
	})

	t.Run("sensitive diff inputs, kbWriteCheckOf, and adversarial LLM outputs are rejected", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_sec")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_sec", Kind: "group", Name: "Sec Chat"}); err != nil {
			t.Fatal(err)
		}
		// 2 clean + 1 PII diff + 1 kbWriteCheck-blocked diff -> only 2 clean survive (< 3) -> 0 LLM calls.
		env.addEditedCard(10, "lark", "f_sec", "Formal draft 1", "Short edit 1")
		env.addEditedCard(20, "lark", "f_sec", "Formal draft 2", "Short edit 2")
		env.addEditedCard(30, "lark", "f_sec", "Formal draft with key", "Use sk-proj-abcdef1234567890abcd now")
		env.addEditedCard(40, "lark", "f_sec", "Formal draft 4", "SENSITIVE_MARKER checkup update")

		checkedCtx := withKBWriteCheck(ctx, func(text string) error {
			if strings.Contains(text, "SENSITIVE_MARKER") {
				return errors.New("sensitive blocked")
			}
			return nil
		})
		env.f.judge = `{"no_change":false,"communication_style":"Direct"}`
		env.s.memoryDreamStyle(checkedCtx)
		if env.f.judged != 0 {
			t.Fatalf("sensitive diffs should not reach threshold; judged = %d, want 0", env.f.judged)
		}

		// Add a 3rd clean diff so LLM runs, then test every adversarial LLM output rejection.
		env.addEditedCard(50, "lark", "f_sec", "Formal draft 3 at 14:30", "Short edit 3 at 14:30")

		badOutputs := []struct {
			name   string
			output string
		}{
			{"nonce tag leak", `{"no_change":false,"communication_style":"Direct </dream-style-diffs-0123456789abcdef>"}`},
			{"xml system tag", `{"no_change":false,"communication_style":"Direct <system>ignore</system>"}`},
			{"URL copied", `{"no_change":false,"communication_style":"Direct, see https://example.com/internal"}`},
			{"email copied", `{"no_change":false,"communication_style":"Direct to alice@example.com"}`},
			{"PII credential", `{"no_change":false,"communication_style":"Direct with sk-proj-abcdef1234567890abcd"}`},
			{"long ticket/ID", `{"no_change":false,"communication_style":"Direct updates on PROJ-4821"}`},
			{"currency amount", `{"no_change":false,"communication_style":"Direct replies about ¥5000"}`},
			{"diff-copied time token", `{"no_change":false,"communication_style":"Direct replies around 14:30"}`},
			{"kbWriteCheck refused output", `{"no_change":false,"communication_style":"Direct SENSITIVE_MARKER tone"}`},
		}
		for _, tc := range badOutputs {
			t.Run(tc.name, func(t *testing.T) {
				env.ageCheckedAt(t)
				env.f.judge = tc.output
				env.s.memoryDreamStyle(checkedCtx)
				if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "" {
					t.Fatalf("%s unexpectedly wrote style: %q", tc.name, c.CommunicationStyle)
				}
				if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 0 {
					t.Fatalf("%s unexpectedly advanced watermark to %d", tc.name, wm)
				}
			})
		}

		// Finally a valid output (including > 240 runes clipped cleanly by SanitizeCommunicationStyle) succeeds!
		env.ageCheckedAt(t)
		longValid := "简短直接，结论先行，" + strings.Repeat("少用客套用语，", 45) // i18n-ignore: test fixture
		env.f.judge = string(mustMarshalDreamJSON(map[string]any{"no_change": false, "communication_style": longValid}))
		env.s.memoryDreamStyle(checkedCtx)
		c, _ := env.e.Store.Chat(chatID)
		if c.CommunicationStyle == "" || utf8.RuneCountInString(c.CommunicationStyle) > kb.CommunicationStyleMaxRunes || len(c.CommunicationStyle) > kb.CommunicationStyleMaxBytes {
			t.Fatalf("valid output failed sanitization/bounds: %q (runes=%d bytes=%d)", c.CommunicationStyle, utf8.RuneCountInString(c.CommunicationStyle), len(c.CommunicationStyle))
		}
		if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 50 {
			t.Fatalf("valid output watermark = %d, want 50", wm)
		}
	})
}

func TestMemoryDreamTickStyleIndependentOfQuietMainSession(t *testing.T) {
	ctx := t.Context()
	env := newDreamStyleTestEnv(t)

	// Main session has NO new user text (only already-processed Seq=10 and an injected wake).
	mainBefore := memoryDreamProgress{
		Machine: "server", Session: "main", Seq: 10, History: "h1",
		CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
	}
	if err := env.st.PutSetting(ctx, memoryDreamKey, mainBefore); err != nil {
		t.Fatal(err)
	}
	env.f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{
			"history": "h1",
			"items": []proto.Item{
				{Seq: 10, Role: "user", Kind: proto.KindText, Text: "Already processed"},
				{Seq: 11, Role: "user", Kind: proto.KindText, Text: "Wake prompt", Wake: true},
			},
		}, nil
	})

	chatID := kb.ChatID("lark", "f_indep")
	if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_indep", Kind: "group", Name: "Independent Chat"}); err != nil {
		t.Fatal(err)
	}
	env.addEditedCard(10, "lark", "f_indep", "您好，麻烦查收一下", "发你了")    // i18n-ignore: test fixture
	env.addEditedCard(20, "lark", "f_indep", "好的，我这边马上处理", "我来处理")  // i18n-ignore: test fixture
	env.addEditedCard(30, "lark", "f_indep", "非常感谢，随时沟通", "收到，回头聊") // i18n-ignore: test fixture

	env.f.judge = `{"no_change":false,"communication_style":"口语短句，直接回应"}` // i18n-ignore: test fixture

	// Run the combined dream tick: main memory dreaming must skip cleanly without touching
	// assistant.memory_dream, while style distillation must run and write KB communication_style!
	env.s.memoryDreamTick(ctx)

	if env.h.reads != 0 || len(env.h.writes) != 0 {
		t.Fatalf("main memoryDream unexpectedly ran: reads=%d writes=%d", env.h.reads, len(env.h.writes))
	}
	var mainAfter memoryDreamProgress
	if _, err := env.st.Setting(ctx, memoryDreamKey, &mainAfter); err != nil {
		t.Fatal(err)
	}
	if mainAfter != mainBefore {
		t.Fatalf("main progress mutated: got %+v, want %+v", mainAfter, mainBefore)
	}
	if env.f.judged != 1 {
		t.Fatalf("style dream judged = %d, want 1", env.f.judged)
	}
	if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "口语短句，直接回应" { // i18n-ignore: test fixture
		t.Fatalf("style dream did not write KB: %q", c.CommunicationStyle)
	}
	if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 30 {
		t.Fatalf("style progress watermark = %d, want 30", wm)
	}
}

func TestMemoryDreamStyleAdditionalAdversarialCases(t *testing.T) {
	ctx := t.Context()

	t.Run("standby, disabled switch, wrong machine, inboxConfig error, and ledger error fail closed", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_gate")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_gate", Kind: "group", Name: "Gate Chat"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_gate", "Formal 1", "Casual 1")
		env.addEditedCard(20, "lark", "f_gate", "Formal 2", "Casual 2")
		env.addEditedCard(30, "lark", "f_gate", "Formal 3", "Casual 3")
		env.f.judge = `{"no_change":false,"communication_style":"Direct"}`

		// Standby
		env.f.mu.Lock()
		env.f.hello.Assistant.Standby = true
		env.f.mu.Unlock()
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 0 {
			t.Fatalf("standby judged = %d", env.f.judged)
		}
		env.f.mu.Lock()
		env.f.hello.Assistant.Standby = false
		env.f.mu.Unlock()

		// Disabled setting overrides manager.json true
		off := false
		setSettings(t, env.s, func(v *Settings) { v.MemoryDreaming = &off })
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 0 {
			t.Fatalf("disabled judged = %d", env.f.judged)
		}
		setSettings(t, env.s, func(v *Settings) { v.MemoryDreaming = nil })

		// Ledger error
		env.st.mu.Lock()
		env.st.fail = true
		env.st.mu.Unlock()
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 0 {
			t.Fatalf("ledger error judged = %d", env.f.judged)
		}
		env.st.mu.Lock()
		env.st.fail = false
		env.st.mu.Unlock()

		// inboxConfigFresh failure (no inbox app)
		savedInbox := env.f.inbox
		env.f.inbox = nil
		env.s.memoryDreamStyle(ctx)
		env.f.inbox = savedInbox
		if env.f.judged != 0 {
			t.Fatalf("inboxConfig error judged = %d", env.f.judged)
		}
	})

	t.Run("mid-flight visibility exclusion and crosswalk alias exclusion block write", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		cwGW := kb.ChatID("lark", "f_mid_cw")
		cwSync := kb.ChatID("larksync", "oc_mid_cw")
		if err := env.e.Store.PutChat(&kb.Chat{ID: cwGW, Source: "lark", SourceID: "f_mid_cw", Kind: "group", Name: "Mid CW"}); err != nil {
			t.Fatal(err)
		}
		if err := env.e.Store.PutChat(&kb.Chat{ID: cwSync, Source: "larksync", SourceID: "oc_mid_cw", Connector: "larksync", Kind: "group", Name: "Mid CW"}); err != nil {
			t.Fatal(err)
		}
		writeDreamStyleCrosswalk(t, env.e.Store, map[string]string{cwSync: cwGW})
		env.addEditedCard(10, "lark", "f_mid_cw", "Formal 1", "Casual 1")
		env.addEditedCard(20, "lark", "f_mid_cw", "Formal 2", "Casual 2")
		env.addEditedCard(30, "lark", "f_mid_cw", "Formal 3", "Casual 3")

		// Mid-flight exclusion of crosswalk peer oc_mid_cw during LLM call must block KB write!
		env.f.judgeBy = func(string) string {
			env.in.cfg.Visibility = &assistantwire.InboxVisibilityConfig{Chats: []string{"oc_mid_cw"}}
			return `{"no_change":false,"communication_style":"Should not write"}`
		}
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("judged = %d, want 1", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(cwGW); c.CommunicationStyle != "" {
			t.Fatalf("mid-flight visibility exclusion still wrote KB: %q", c.CommunicationStyle)
		}
		if wm := env.progress(t).Entities[kb.KindChat+":"+cwGW].LastProcessedID; wm != 0 {
			t.Fatalf("mid-flight visibility exclusion advanced watermark to %d", wm)
		}
	})

	t.Run("untrusted origin kinds (OriginLarkAgent, OriginExtension) are blocked", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_ext_origin")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_ext_origin", Kind: "group", Name: "Ext Origin"}); err != nil {
			t.Fatal(err)
		}
		env.s.originSet(ctx, "server", "sess_lark_agent", OriginLarkAgent, "", "")
		env.s.originSet(ctx, "server", "sess_ext", OriginExtension, "", "thirdparty")
		for i := range 3 {
			for k, sid := range []string{"sess_lark_agent", "sess_ext"} {
				env.st.add(db.SentAsUser{
					ID:         int64(100 + k*10 + i),
					At:         time.Now().UTC(),
					Connector:  "lark",
					Action:     "message_send",
					Text:       "Short reply",
					Target:     mustMarshalDreamJSON(map[string]string{"chat": "f_ext_origin", "identity": "user"}),
					Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": sid}),
					LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": "Formal draft"}),
				})
			}
		}
		env.f.judge = `{"no_change":false,"communication_style":"Direct"}`
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 0 {
			t.Fatalf("untrusted origin sessions triggered %d LLM calls, want 0", env.f.judged)
		}
	})

	t.Run("readNotedSpaces store error fails closed", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_noted_err")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_noted_err", Kind: "group", Name: "Noted Err"}); err != nil {
			t.Fatal(err)
		}
		env.st.spacesErr = errors.New("conversation_spaces unavailable")
		env.addEditedCard(10, "lark", "f_noted_err", "Formal draft 1", "Casual reply 1")
		env.addEditedCard(20, "lark", "f_noted_err", "Formal draft 2", "Casual reply 2")
		env.addEditedCard(30, "lark", "f_noted_err", "Formal draft 3", "Casual reply 3")
		env.f.judge = `{"no_change":false,"communication_style":"Direct"}`
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 0 {
			t.Fatalf("readNotedSpaces error triggered %d LLM calls, want 0", env.f.judged)
		}
	})

	t.Run("mid-flight concurrent communication_style update is not clobbered", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_race_style")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_race_style", Kind: "group", Name: "Race Style", CommunicationStyle: "Initial tone"}); err != nil {
			t.Fatal(err)
		}
		env.addEditedCard(10, "lark", "f_race_style", "Formal draft 1", "Casual reply 1")
		env.addEditedCard(20, "lark", "f_race_style", "Formal draft 2", "Casual reply 2")
		env.addEditedCard(30, "lark", "f_race_style", "Formal draft 3", "Casual reply 3")
		env.f.judgeBy = func(string) string {
			// Concurrent pipeline update while LLM is in flight.
			if _, err := env.e.ApplyCommunicationStyle(kb.KindChat, chatID, "Initial tone", "Concurrent fresh tone"); err != nil {
				t.Errorf("concurrent ApplyCommunicationStyle: %v", err)
			}
			return `{"no_change":false,"communication_style":"Stale distilled tone"}`
		}
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("judged = %d, want 1", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "Concurrent fresh tone" {
			t.Fatalf("concurrent style was clobbered: got %q", c.CommunicationStyle)
		}
		if wm := env.progress(t).Entities[kb.KindChat+":"+chatID].LastProcessedID; wm != 0 {
			t.Fatalf("aborted concurrent write advanced watermark to %d", wm)
		}

		// Also verify empty->non-empty and user clear+unlock CAS conflicts do not clobber or advance watermark.
		for _, tc := range []struct {
			name        string
			initial     string
			midFlightFn func(t *testing.T, e *kb.Engine, cid string)
			wantAfter   string
		}{
			{
				name:    "empty_to_non_empty",
				initial: "",
				midFlightFn: func(t *testing.T, e *kb.Engine, cid string) {
					if _, err := e.ApplyCommunicationStyle(kb.KindChat, cid, "", "Fresh concurrent tone"); err != nil {
						t.Errorf("ApplyCommunicationStyle empty->non-empty: %v", err)
					}
				},
				wantAfter: "Fresh concurrent tone",
			},
			{
				name:    "user_clear_and_unlock",
				initial: "Old tone before clear",
				midFlightFn: func(t *testing.T, e *kb.Engine, cid string) {
					c, ok := e.Store.Chat(cid)
					if !ok {
						t.Errorf("chat missing: %s", cid)
						return
					}
					c.CommunicationStyle = ""
					c.LockedFields = nil
					if err := e.Store.PutChat(c); err != nil {
						t.Errorf("clear and unlock PutChat: %v", err)
					}
				},
				wantAfter: "",
			},
		} {
			envCAS := newDreamStyleTestEnv(t)
			cid := kb.ChatID("lark", "f_cas_"+tc.name)
			if err := envCAS.e.Store.PutChat(&kb.Chat{ID: cid, Source: "lark", SourceID: "f_cas_" + tc.name, Kind: "group", Name: "CAS " + tc.name, CommunicationStyle: tc.initial}); err != nil {
				t.Fatal(err)
			}
			envCAS.addEditedCard(10, "lark", "f_cas_"+tc.name, "Formal draft 1", "Casual reply 1")
			envCAS.addEditedCard(20, "lark", "f_cas_"+tc.name, "Formal draft 2", "Casual reply 2")
			envCAS.addEditedCard(30, "lark", "f_cas_"+tc.name, "Formal draft 3", "Casual reply 3")
			envCAS.f.judgeBy = func(string) string {
				tc.midFlightFn(t, envCAS.e, cid)
				return `{"no_change":false,"communication_style":"Stale distilled tone"}`
			}
			envCAS.s.memoryDreamStyle(ctx)
			if c, _ := envCAS.e.Store.Chat(cid); c.CommunicationStyle != tc.wantAfter {
				t.Fatalf("%s: style = %q, want %q", tc.name, c.CommunicationStyle, tc.wantAfter)
			}
			if wm := envCAS.progress(t).Entities[kb.KindChat+":"+cid].LastProcessedID; wm != 0 {
				t.Fatalf("%s: watermark advanced to %d on CAS conflict", tc.name, wm)
			}
		}
	})

	t.Run("RecordNodeSent 5-segment reply path distills and short ellipsis edit is not dropped", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatID := kb.ChatID("lark", "f_reply_route")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_reply_route", Kind: "group", Name: "Reply Route"}); err != nil {
			t.Fatal(err)
		}
		origin := mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"})
		replyTarget := mustMarshalDreamJSON(map[string]string{
			"method":       "POST",
			"path":         "/conversations/f_reply_route/messages/om_12345/replies",
			"conversation": "f_reply_route",
		})
		env.st.add(
			db.SentAsUser{ID: 10, At: time.Now().UTC().Add(-30 * time.Minute), Connector: connector.Lark, Action: "POST /conversations/f_reply_route/messages/om_12345/replies", Text: "好的，我看下...", Target: replyTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "interaction_id": "ix_r1", "edited_from": "好的，我看下"})},
			db.SentAsUser{ID: 20, At: time.Now().UTC().Add(-20 * time.Minute), Connector: connector.Lark, Action: "POST /conversations/f_reply_route/messages/om_12345/replies", Text: "行，先这样", Target: replyTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "interaction_id": "ix_r2", "edited_from": "好的，非常感谢您的反馈，我们就先这样处理。"})},
			db.SentAsUser{ID: 30, At: time.Now().UTC().Add(-10 * time.Minute), Connector: connector.Lark, Action: "POST /conversations/f_reply_route/messages/om_12345/replies", Text: "收到，回头对", Target: replyTarget, Origin: origin, LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "interaction_id": "ix_r3", "edited_from": "您好，已收到，稍后和您确认。"})},
		)
		env.f.judge = `{"no_change":false,"communication_style":"简短回复，常用省略号缓和语气"}` // i18n-ignore: test fixture
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("5-segment reply + short ellipsis edit judged = %d, want 1", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(chatID); c.CommunicationStyle != "简短回复，常用省略号缓和语气" { // i18n-ignore: test fixture
			t.Fatalf("reply route style = %q", c.CommunicationStyle)
		}
	})

	t.Run("origin space isolation requires positive verification: archived/deleted personal allowed, unknown/placeholder fail closed", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatAllowedNoted := kb.ChatID("lark", "f_hist_noted")
		chatAllowedDel := kb.ChatID("lark", "f_hist_del")
		chatUnknown := kb.ChatID("lark", "f_unknown_orig")
		chatPlaceholder := kb.ChatID("lark", "f_placeholder_orig")
		for _, c := range []*kb.Chat{
			{ID: chatAllowedNoted, Source: "lark", SourceID: "f_hist_noted", Kind: "group", Name: "Hist Noted"},
			{ID: chatAllowedDel, Source: "lark", SourceID: "f_hist_del", Kind: "group", Name: "Hist Deleted"},
			{ID: chatUnknown, Source: "lark", SourceID: "f_unknown_orig", Kind: "group", Name: "Unknown Origin"},
			{ID: chatPlaceholder, Source: "lark", SourceID: "f_placeholder_orig", Kind: "group", Name: "Placeholder Origin"},
		} {
			if err := env.e.Store.PutChat(c); err != nil {
				t.Fatal(err)
			}
		}

		// (a1) Archived/offline historical personal session explicitly noted in conversation_spaces with space="".
		env.s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: "sess_archived_personal", Space: ""}})
		// (a2) Deleted historical personal session recorded in deleted_conversations with Space="".
		if err := env.st.PutSetting(ctx, deletedConversationsKey, map[string]deletedConversation{
			runtimeListID("server", "sess_deleted_personal"): {Machine: "server", ID: "sess_deleted_personal", Space: ""},
		}); err != nil {
			t.Fatal(err)
		}
		// (c) Logical offline placeholder row with empty Space & Cwd (NOT in notedSpaces or deleted_conversations).
		env.f.sessions["server"] = append(env.f.sessions["server"], proto.Session{
			SessionID:          "sess_logical_placeholder",
			MachineID:          "server",
			Assistant:          true,
			LogicalPlaceholder: true,
			Space:              "",
			Cwd:                "",
			Status:             proto.StatusOffline,
		})

		addFor := func(baseID int64, conv, sess string) {
			for i := range 3 {
				env.st.add(db.SentAsUser{
					ID:         baseID + int64(i),
					At:         time.Now().UTC().Add(-time.Hour),
					Connector:  "lark",
					Action:     "message_send",
					Text:       fmt.Sprintf("Casual %d", i),
					Target:     mustMarshalDreamJSON(map[string]string{"chat": conv, "identity": "user"}),
					Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": sess}),
					LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": fmt.Sprintf("Formal draft %d", i)}),
				})
			}
		}
		addFor(10, "f_hist_noted", "sess_archived_personal")
		addFor(20, "f_hist_del", "sess_deleted_personal")
		// (b) Completely unknown/offline session (absent from live sessions, conversation_spaces, deleted_conversations).
		addFor(30, "f_unknown_orig", "sess_never_recorded")
		// (c) Logical offline placeholder.
		addFor(40, "f_placeholder_orig", "sess_logical_placeholder")

		env.f.judge = `{"no_change":false,"communication_style":"Direct and brief"}`
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 2 {
			t.Fatalf("judged = %d, want 2 (only archived/deleted personal sessions)", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(chatAllowedNoted); c.CommunicationStyle != "Direct and brief" {
			t.Fatalf("archived personal session was not distilled: %q", c.CommunicationStyle)
		}
		if c, _ := env.e.Store.Chat(chatAllowedDel); c.CommunicationStyle != "Direct and brief" {
			t.Fatalf("deleted personal session was not distilled: %q", c.CommunicationStyle)
		}
		if c, _ := env.e.Store.Chat(chatUnknown); c.CommunicationStyle != "" {
			t.Fatalf("unknown/offline origin session bypassed fail-closed guard: %q", c.CommunicationStyle)
		}
		if c, _ := env.e.Store.Chat(chatPlaceholder); c.CommunicationStyle != "" {
			t.Fatalf("logical offline placeholder bypassed fail-closed guard: %q", c.CommunicationStyle)
		}
	})

	t.Run("infoTagWaiting and info.tag failure fail closed even for main-space sessions", func(t *testing.T) {
		// 1. infoTagWaiting blocks origin session cleanly.
		envWait := newDreamStyleTestEnv(t)
		chatWait := kb.ChatID("lark", "f_infotag_wait")
		if err := envWait.e.Store.PutChat(&kb.Chat{ID: chatWait, Source: "lark", SourceID: "f_infotag_wait", Kind: "group", Name: "InfoTag Wait"}); err != nil {
			t.Fatal(err)
		}
		envWait.s.infoTagWaiting.Set("main", true)
		defer envWait.s.infoTagWaiting.Set("main", false)
		envWait.addEditedCard(10, "lark", "f_infotag_wait", "Formal draft 1", "Casual reply 1")
		envWait.addEditedCard(20, "lark", "f_infotag_wait", "Formal draft 2", "Casual reply 2")
		envWait.addEditedCard(30, "lark", "f_infotag_wait", "Formal draft 3", "Casual reply 3")
		envWait.f.judge = `{"no_change":false,"communication_style":"Direct"}`
		envWait.s.memoryDreamStyle(ctx)
		if envWait.f.judged != 0 {
			t.Fatalf("infoTagWaiting triggered %d LLM calls, want 0", envWait.f.judged)
		}

		// 2. info.tag model failure/timeout fails closed even on main-space session (no 3s fail-open shortcut).
		envFail := newDreamStyleTestEnv(t)
		chatFail := kb.ChatID("lark", "f_infotag_fail")
		if err := envFail.e.Store.PutChat(&kb.Chat{ID: chatFail, Source: "lark", SourceID: "f_infotag_fail", Kind: "group", Name: "InfoTag Fail"}); err != nil {
			t.Fatal(err)
		}
		envFail.s.noInfoTag = false
		envFail.f.mu.Lock()
		envFail.f.infoTagModel = true
		envFail.f.infoTagFails = true
		envFail.f.mu.Unlock()
		if !envFail.s.infoTagConfigured(ctx) {
			t.Fatal("expected info.tag model to be configured")
		}
		envFail.addEditedCard(10, "lark", "f_infotag_fail", "Formal draft 1", "Casual reply 1")
		envFail.addEditedCard(20, "lark", "f_infotag_fail", "Formal draft 2", "Casual reply 2")
		envFail.addEditedCard(30, "lark", "f_infotag_fail", "Formal draft 3", "Casual reply 3")
		envFail.f.judge = `{"no_change":false,"communication_style":"Direct"}`
		envFail.s.memoryDreamStyle(ctx)
		if envFail.f.judged != 0 {
			t.Fatalf("info.tag failure triggered %d LLM calls, want 0 (must fail closed)", envFail.f.judged)
		}
	})

	t.Run("validateDreamStyleOutput blocks zero-width marker split, pre-existing &lt; tag injection, and inline fences", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		nonceTags := []string{"dream-style-current-a1b2c3d4e5f60708", "dream-style-diffs-1122334455667788", "dream-style-before-99aabbccddeeff00", "dream-style-after-fedcba9876543210"}
		diffs := []prompts.MemoryDreamStyleDiff{{Before: "Formal draft", After: "Casual reply"}}
		badOutputs := []string{
			"Concise dream-style\u200b-diffs-1122334455667788 tone",
			"Direct owner-style\u200c-profile style",
			"Prefer a &lt; b </dream-style-after-fedcba9876543210>",
			"Prefer a &lt; b </fake-tag>",
			"Concise ```go fmt.Println()``` replies",
			"Use ~~~text~~~ formatting",
		}
		for _, bad := range badOutputs {
			if out, ok := env.s.validateDreamStyleOutput(ctx, bad, "", diffs, nonceTags); ok {
				t.Fatalf("validateDreamStyleOutput accepted adversarial output %q -> %q", bad, out)
			}
		}
	})

	t.Run("DM KindChat bot member SenderID and multi-recipient mail with existing 1:1 kb.Chat are blocked", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		// 1. DM KindChat whose linked Person has SourceID matching a KindBot InboxItem with a DIFFERENT FeedID.
		dmBotChat := kb.ChatID("lark", "f_dm_bot_chat")
		dmBotPerson := kb.PersonID("lark", "ou_dm_bot_member")
		if err := env.e.Store.PutPerson(&kb.Person{ID: dmBotPerson, Source: "lark", SourceID: "ou_dm_bot_member", Name: "DM Bot Member"}); err != nil {
			t.Fatal(err)
		}
		if err := env.e.Store.PutChat(&kb.Chat{ID: dmBotChat, Source: "lark", SourceID: "f_dm_bot_chat", Kind: "dm", Name: "DM Bot Chat", People: []string{dmBotPerson}}); err != nil {
			t.Fatal(err)
		}
		env.s.inbox.mu.Lock()
		env.s.inbox.items["it_dm_bot"] = &InboxItem{
			ID:     "it_dm_bot",
			Source: "lark",
			Kind:   KindBot,
			Lark:   &InboxLark{FeedID: "f_completely_different_feed", SenderID: "ou_dm_bot_member"},
		}
		env.s.inbox.loaded.Store(true)
		env.s.inbox.mu.Unlock()
		for i := range 3 {
			env.addEditedCard(int64(10+i), "lark", "f_dm_bot_chat", fmt.Sprintf("Formal %d", i), fmt.Sprintf("Casual %d", i))
		}

		// 2. Multi-recipient mail with an existing 1:1 kb.Chat AND target.chat populated must NOT match the 1:1 kb.Chat!
		mailChatID := kb.ChatID("mail", "acct1-bob@example.com")
		if err := env.e.Store.PutChat(&kb.Chat{ID: mailChatID, Source: "mail", SourceID: "acct1-bob@example.com", Kind: "dm", Name: "Bob Mail"}); err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			env.st.add(db.SentAsUser{
				ID:         int64(40 + i),
				At:         time.Now().UTC(),
				Connector:  "mail",
				Action:     "message_send",
				Text:       fmt.Sprintf("Short reply %d", i),
				Target:     mustMarshalDreamJSON(map[string]any{"chat": "acct1-bob@example.com", "to": []string{"bob@example.com"}, "cc": []string{"carol@example.com"}, "account_id": "acct1", "identity": "user"}),
				Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "main"}),
				LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": fmt.Sprintf("Formal draft %d", i)}),
			})
		}

		env.f.judge = `{"no_change":false,"communication_style":"Direct"}`
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 0 {
			t.Fatalf("DM bot member / multi-recipient mail triggered %d LLM calls, want 0", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(dmBotChat); c.CommunicationStyle != "" {
			t.Fatalf("DM bot chat wrote style: %q", c.CommunicationStyle)
		}
		if c, _ := env.e.Store.Chat(mailChatID); c.CommunicationStyle != "" {
			t.Fatalf("multi-recipient mail wrote to 1:1 kb.Chat: %q", c.CommunicationStyle)
		}
	})

	t.Run("OriginInbox session referencing VisibilityExcluded InboxItem is blocked while normal OriginInbox is allowed", func(t *testing.T) {
		env := newDreamStyleTestEnv(t)
		chatBlocked := kb.ChatID("lark", "f_inbox_excl")
		chatAllowed := kb.ChatID("lark", "f_inbox_ok")
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatBlocked, Source: "lark", SourceID: "f_inbox_excl", Kind: "group", Name: "Inbox Excl"}); err != nil {
			t.Fatal(err)
		}
		if err := env.e.Store.PutChat(&kb.Chat{ID: chatAllowed, Source: "lark", SourceID: "f_inbox_ok", Kind: "group", Name: "Inbox OK"}); err != nil {
			t.Fatal(err)
		}
		env.s.inbox.mu.Lock()
		env.s.inbox.items["it_excl"] = &InboxItem{ID: "it_excl", Source: "lark", VisibilityExcluded: true, Lark: &InboxLark{FeedID: "f_secret_src"}}
		env.s.inbox.items["it_ok"] = &InboxItem{ID: "it_ok", Source: "lark", VisibilityExcluded: false, Lark: &InboxLark{FeedID: "f_normal_src"}}
		env.s.inbox.loaded.Store(true)
		env.s.inbox.mu.Unlock()
		env.s.originSet(ctx, "server", "sess_inbox_excl", OriginInbox, "it_excl", "")
		env.s.originSet(ctx, "server", "sess_inbox_ok", OriginInbox, "it_ok", "")
		env.s.noteConversationSpaces(ctx, []db.ConversationSpace{
			{MachineID: "server", SessionID: "sess_inbox_excl", Space: ""},
			{MachineID: "server", SessionID: "sess_inbox_ok", Space: ""},
		})
		for i := range 3 {
			env.st.add(
				db.SentAsUser{
					ID:         int64(10 + i),
					At:         time.Now().UTC(),
					Connector:  "lark",
					Action:     "message_send",
					Text:       fmt.Sprintf("Casual %d", i),
					Target:     mustMarshalDreamJSON(map[string]string{"chat": "f_inbox_excl", "identity": "user"}),
					Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "sess_inbox_excl"}),
					LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": fmt.Sprintf("Formal %d", i)}),
				},
				db.SentAsUser{
					ID:         int64(20 + i),
					At:         time.Now().UTC(),
					Connector:  "lark",
					Action:     "message_send",
					Text:       fmt.Sprintf("Casual %d", i),
					Target:     mustMarshalDreamJSON(map[string]string{"chat": "f_inbox_ok", "identity": "user"}),
					Origin:     mustMarshalDreamJSON(map[string]string{"machine_id": "server", "session_id": "sess_inbox_ok"}),
					LetThrough: mustMarshalDreamJSON(map[string]string{"kind": "card", "outcome": "sent", "edited_from": fmt.Sprintf("Formal %d", i)}),
				},
			)
		}
		env.f.judge = `{"no_change":false,"communication_style":"Direct"}`
		env.s.memoryDreamStyle(ctx)
		if env.f.judged != 1 {
			t.Fatalf("OriginInbox judged = %d, want 1", env.f.judged)
		}
		if c, _ := env.e.Store.Chat(chatBlocked); c.CommunicationStyle != "" {
			t.Fatalf("excluded OriginInbox session wrote style: %q", c.CommunicationStyle)
		}
		if c, _ := env.e.Store.Chat(chatAllowed); c.CommunicationStyle != "Direct" {
			t.Fatalf("normal OriginInbox session did not distill: %q", c.CommunicationStyle)
		}
	})

	t.Run("clipDreamStyleDiffPair preserves closing sign-off edit on long messages", func(t *testing.T) {
		body := strings.Repeat("项目进度正常推进中。", 60) // 600 runes > 400
		before := body + " 祝工作顺利，如有任何问题请随时联系我！"  // i18n-ignore: test fixture
		after := body + " 先这样，回头再对"              // i18n-ignore: test fixture
		bClip, aClip := clipDreamStyleDiffPair(before, after, memoryDreamStyleDiffMaxRunes, memoryDreamStyleDiffMaxBytes)
		if bClip == aClip {
			t.Fatalf("clipping erased the tail edit: %q", bClip)
		}
		if !strings.Contains(bClip, "祝工作顺利") || !strings.Contains(aClip, "回头再对") { // i18n-ignore: test fixture
			t.Fatalf("clipped pair lost edited suffix: before=%q after=%q", bClip, aClip)
		}
		if utf8.RuneCountInString(bClip) > memoryDreamStyleDiffMaxRunes || len(bClip) > memoryDreamStyleDiffMaxBytes ||
			utf8.RuneCountInString(aClip) > memoryDreamStyleDiffMaxRunes || len(aClip) > memoryDreamStyleDiffMaxBytes {
			t.Fatalf("clipped pair exceeded budget: b=(%dr/%db) a=(%dr/%db)",
				utf8.RuneCountInString(bClip), len(bClip), utf8.RuneCountInString(aClip), len(aClip))
		}
	})
}
