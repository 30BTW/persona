package syncjob

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
	"github.com/nwverse/persona/server/extensions/lark/syncstore/syncstoretest"
)

// syncWorld is the sync with a made-up platform, the host's storage in memory and a knowledge base that takes documents.
type syncWorld struct {
	*syncstoretest.Records
	t      *testing.T
	clk    *syncreadtest.Clock
	open   *syncreadtest.Open
	sync   *Sync
	tokens *tokens
	taken  []string // each document the knowledge base took: its id and revision
	puts   int
	// put, when set, decides over a batch: whether it is stored, and what the call answers.
	put     func() (stored bool, err error)
	changed []string
	stubs   []wire.KBEntry
}

func (w *syncWorld) KBList(_ context.Context, p wire.KBListParams) (wire.KBListResult, error) {
	if !p.BodylessOnly || p.ExcludeSource != syncread.ConnectorID || p.Limit != syncrun.StubLimit {
		w.t.Errorf("kb.list %+v", p)
	}
	return wire.KBListResult{Items: w.stubs}, nil
}

func (w *syncWorld) PutItems(_ context.Context, p wire.ConnectorItemsPutParams) (wire.ConnectorItemsPut, error) {
	w.puts++
	stored, err := true, error(nil)
	if w.put != nil {
		stored, err = w.put()
	}
	if p.Contribution != syncread.ConnectorID || len(p.Items) == 0 || len(p.Items) > 200 {
		w.t.Errorf("connector.items.put of %d items for %q", len(p.Items), p.Contribution)
	}
	if stored {
		for _, it := range p.Items {
			w.taken = append(w.taken, fmt.Sprintf("%s@%d", it.ID, it.Revision))
		}
	}
	return wire.ConnectorItemsPut{Written: len(p.Items)}, err
}

func (w *syncWorld) ConnectorChanged(contribution, scope string) error {
	w.changed = append(w.changed, contribution+" "+scope)
	return nil
}

const (
	testOwner   = "ou_me"
	testAccount = "feishu:t1:" + testOwner
)

func newSyncWorld(t *testing.T) *syncWorld {
	t.Setenv("PERSONA_LARKSYNC_SITES", `{"primary~a":["personal.example.test"]}`)
	t.Setenv("PERSONA_TEST_LARKSYNC_UNTHROTTLED", "1")
	w := &syncWorld{Records: syncstoretest.New(syncstore.Collections), t: t, clk: syncreadtest.NewClock()}
	w.open = syncreadtest.NewOpen(t, w.clk)
	syncreadtest.EmptyDocs(w.open)
	w.restart()
	return w
}

// tokens are what the host's refreshes left, as the extension's token source keeps them.
type tokens struct {
	mu    sync.Mutex
	now   func() time.Time
	token string
	ends  time.Time
}

func (k *tokens) UserToken(_ context.Context, account string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if account != testAccount || k.token == "" || !k.ends.After(k.now()) {
		return "", errors.New("no token")
	}
	return k.token, nil
}

func (k *tokens) Refused(_, token string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.token != token {
		return nil
	}
	k.token = ""
	return &syncread.Error{Kind: syncread.ErrKindTransient, Op: "token", Msg: "no token"}
}

// restart is the extension's next process. The access token survives, as the host keeps it sealed.
func (w *syncWorld) restart() {
	if w.tokens == nil {
		w.tokens = &tokens{now: w.clk.Now}
	}
	w.sync = New(w.tokens, w.clk.Now)
	w.sync.Use(w)
}

func (w *syncWorld) account() syncstore.Account {
	return syncstore.Account{Key: "primary~a", BotID: "primary", AccountID: testAccount, Tier: syncread.TierDocs,
		AppID: "cli_a", Domain: w.open.URL, Enabled: true, Hour: 3, AuthorizedAt: w.clk.Now().Add(-time.Hour)}
}

// setUp writes an account as the host does.
func (w *syncWorld) setUp(a syncstore.Account) {
	w.t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		w.t.Fatal(err)
	}
	w.Put("accounts", a.Key, raw)
}

// refresh is the host refreshing the account's token through the extension.
func (w *syncWorld) refresh(token string) {
	w.tokens.mu.Lock()
	defer w.tokens.mu.Unlock()
	w.tokens.token, w.tokens.ends = token, w.clk.Now().Add(2*time.Hour)
}

func (w *syncWorld) tick() {
	w.t.Helper()
	if err := w.sync.Tick(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *syncWorld) run() syncrun.State {
	w.t.Helper()
	r, err := w.sync.store.Run(w.t.Context(), "primary~a")
	if err != nil {
		w.t.Fatal(err)
	}
	return r.State
}

// docs puts documents in the account's Drive, all at one revision.
func (w *syncWorld) docs(rev int, text string, tokens ...string) {
	var files []any
	for _, tok := range tokens {
		syncreadtest.DocxDoc(w.open, tok, rev, text+" "+tok)
		files = append(files, map[string]any{"token": tok, "name": "T " + tok, "type": "docx", "url": "https://personal.example.test/docx/" + tok,
			"modified_time": syncreadtest.Secs(w.clk.Now()), "owner_id": testOwner})
	}
	w.open.Data("/open-apis/drive/v1/files", map[string]any{"files": files})
}

func (w *syncWorld) chats(cursor string) wire.ConnectorChangesResult {
	w.t.Helper()
	r, err := w.sync.changes(w.t.Context(), wire.ConnectorChangesParams{Contribution: syncread.ConnectorID, Cursor: cursor})
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// Without an account the sync does nothing at all, and says it is not set up.
func TestSyncWithoutAccounts(t *testing.T) {
	w := newSyncWorld(t)
	w.tick()
	if st, err := w.sync.status(t.Context(), wire.ConnectorParams{}); err != nil || st.State != wire.ConnectorStateNotConfigured {
		t.Fatalf("status %+v, %v", st, err)
	}
	if w.Commits != 0 || w.puts != 0 || len(w.open.AuthHeaders()) != 0 {
		t.Fatalf("%d commits, %d puts, %d calls", w.Commits, w.puts, len(w.open.AuthHeaders()))
	}
}

// An account is read when it is due, its documents reach the knowledge base once, and another process goes on from there.
func TestSyncHandsOverDocumentsOnce(t *testing.T) {
	w := newSyncWorld(t)
	w.setUp(w.account())
	w.docs(1, "one", "docA", "docB")
	w.refresh("tok")
	w.tick()
	if got := slices.Sorted(slices.Values(w.taken)); !slices.Equal(got, []string{"docA@1", "docB@1"}) {
		t.Fatalf("the knowledge base took %v", got)
	}
	st := w.run()
	if want := syncrun.NextSlot(w.clk.Now(), 3, "primary~a"); st.Health != "ok" || st.LastDocs != 2 || !st.NextRunAt.Equal(want) {
		t.Fatalf("after the run: %+v, want the next at %s", st, want)
	}
	for _, h := range w.open.AuthHeaders() {
		if h != "Bearer tok" {
			t.Fatalf("read with %q", h)
		}
	}

	// Not due, and nothing left to hand over.
	w.restart()
	calls := len(w.open.AuthHeaders())
	w.tick()
	if len(w.open.AuthHeaders()) != calls || w.puts != 1 {
		t.Fatalf("read or handed over again: %d calls, %d puts", len(w.open.AuthHeaders())-calls, w.puts)
	}

	// The next day one changed.
	w.clk.Advance(24 * time.Hour)
	w.docs(2, "two", "docB")
	w.refresh("tok")
	w.tick()
	if got := w.taken[2:]; !slices.Equal(got, []string{"docB@2"}) {
		t.Fatalf("the next day the knowledge base took %v", got)
	}
}

// A document another source left in the knowledge base with a link and no body is read too.
func TestSyncRejectsDocumentsFromOtherSources(t *testing.T) {
	w := newSyncWorld(t)
	w.setUp(w.account())
	w.docs(1, "one")
	const doc = "doxlinked000000000000000001"
	syncreadtest.DocxDoc(w.open, doc, 4, "found by its link")
	w.open.Handle("/open-apis/drive/v1/metas/batch_query", func(rw http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteData(rw, map[string]any{"metas": []any{map[string]any{"doc_token": doc, "doc_type": "docx", "title": "T", "owner_id": "ou_other",
			"latest_modify_time": syncreadtest.Secs(w.clk.Now()), "url": "https://example.feishu.cn/docx/" + doc}}})
	})
	// As kb.list has them (kb.itemEntry): the link is in extra.
	w.stubs = []wire.KBEntry{{Kind: "docs", ID: "other", Source: "chat", Extra: "https://example.feishu.cn/docx/" + doc, Seen: w.clk.Now()}}
	w.refresh("tok")
	w.tick()
	if len(w.taken) != 0 || w.open.Count("/open-apis/drive/v1/metas/batch_query") != 0 {
		t.Fatalf("took %v, run %+v", w.taken, w.run())
	}
}

// Documents go in batches the host takes. A batch that failed, or whose answer was lost, goes again: none is skipped.
func TestSyncPushesDocumentsInBatches(t *testing.T) {
	w := newSyncWorld(t)
	w.setUp(w.account())
	run := syncstore.Run{AuthorizedAt: w.account().AuthorizedAt, State: syncrun.State{Health: "ok", NextRunAt: w.clk.Now().Add(time.Hour)}}
	if err := w.sync.store.SaveRun(t.Context(), "primary~a", run); err != nil {
		t.Fatal(err)
	}
	// 230 small ones, one of them twice, then 9 whose size alone fills a message.
	var rows []syncrun.Row
	add := func(id string, rev, size int) {
		raw, err := json.Marshal(syncrun.Item{Kind: "docs", ID: syncrun.ItemID(id), Title: id, Revision: int64(rev), Content: strings.Repeat("x", size)})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, syncrun.Row{Kind: syncrun.Doc, CanonicalKey: id, Payload: raw})
	}
	var want []string
	add("d000", 1, 10)
	for i := range 230 {
		id := fmt.Sprintf("d%03d", i)
		add(id, 2, 10)
		want = append(want, id+"@2")
	}
	for i := range 9 {
		id := fmt.Sprintf("large%d", i)
		add(id, 1, 4<<20)
		want = append(want, id+"@1")
	}
	if err := w.sync.store.For("primary~a").Commit(t.Context(), nil, nil, rows); err != nil {
		t.Fatal(err)
	}

	broken := errors.New("the answer was lost")
	for i := range 20 {
		w.put = func() (bool, error) {
			switch w.puts {
			case 1:
				return false, errors.New("the knowledge base is off")
			case 3:
				return true, broken
			}
			return true, nil
		}
		err := w.sync.Tick(t.Context())
		if err == nil {
			break
		}
		if i == 19 {
			t.Fatalf("still failing: %v", err)
		}
		w.restart()
	}
	seen := map[string]bool{}
	var got []string
	for _, id := range w.taken {
		if !seen[id] {
			seen[id] = true
			got = append(got, id)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%d documents, want %d: %v", len(got), len(want), got)
	}
	// 100, 100, 31 with the first of the large ones, and the rest by size; two calls failed.
	if w.puts < 7 || w.puts > 9 {
		t.Fatalf("%d calls", w.puts)
	}
}

// The knowledge base takes chats by sequence and keeps the position itself. An answer is bounded by rows and by size.
func TestSyncAnswersChatsBySequence(t *testing.T) {
	w := newSyncWorld(t)
	var rows []syncrun.Row
	add := func(id string, size int) {
		raw, err := json.Marshal(syncrun.ChatBatch{Chat: syncrun.SourceChat{ID: syncread.ChatID(id), Name: id, Kind: "group"}})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, syncrun.Row{Kind: syncrun.Chat, CanonicalKey: id, Payload: append(raw, strings.Repeat(" ", size)...)})
	}
	for i := range changesMost + 3 {
		add(fmt.Sprintf("small%d", i), 0)
	}
	big := strings.Repeat("y", 12<<20)
	for i := range 3 {
		raw, err := json.Marshal(syncrun.ChatBatch{Chat: syncrun.SourceChat{ID: syncread.ChatID(fmt.Sprintf("big%d", i)), Name: big, Kind: "dm"}})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, syncrun.Row{Kind: syncrun.Chat, CanonicalKey: "big", Payload: raw})
	}
	if err := w.sync.store.For("primary~a").Commit(t.Context(), nil, nil, rows); err != nil {
		t.Fatal(err)
	}
	cursor, got, answers := "", []string(nil), []int(nil)
	for more := true; more; {
		r := w.chats(cursor)
		for _, b := range r.Batches {
			got = append(got, b.Chat.ID)
		}
		cursor, more, answers = r.Next, r.More, append(answers, len(r.Batches))
	}
	if want := changesMost + 6; len(got) != want || got[0] != "small0" || got[want-1] != "big2" || len(slices.Compact(slices.Clone(got))) != want {
		t.Fatalf("%d chats of %d: %v", len(got), want, got)
	}
	if !slices.Equal(answers, []int{changesMost, 5, 1}) {
		t.Fatalf("answers of %v chats", answers)
	}
	if r := w.chats(cursor); len(r.Batches) != 0 || r.More || r.Next != cursor {
		t.Fatalf("at the end: %d more, next %q after %q", len(r.Batches), r.Next, cursor)
	}
}

// The extension waits for the host's token and never gets one itself. One the platform refuses is not used again, and is
// no reason to ask the owner to authorize again: the host finds that out when it refreshes.
func TestSyncWaitsForTheHostsToken(t *testing.T) {
	w := newSyncWorld(t)
	w.setUp(w.account())
	w.docs(1, "one", "docA")
	w.tick()
	if n := len(w.open.AuthHeaders()); n != 0 || !w.run().LastRunAt.IsZero() {
		t.Fatalf("%d calls without a token", n)
	}

	list := w.open.Handler("/open-apis/drive/v1/files")
	refused := map[string]bool{"Bearer old": true}
	w.open.Handle("/open-apis/drive/v1/files", func(rw http.ResponseWriter, r *http.Request) {
		if refused[r.Header.Get("Authorization")] {
			syncreadtest.WriteCode(rw, http.StatusUnauthorized, 99991668, "bad token")
			return
		}
		list(rw, r)
	})
	w.refresh("old")
	w.tick()
	if st := w.run(); st.Health != "failing" || st.Failures != 1 {
		t.Fatalf("after a refused token: %+v", st)
	}
	calls := len(w.open.AuthHeaders())
	w.clk.Advance(time.Hour)
	w.tick()
	if len(w.open.AuthHeaders()) != calls {
		t.Fatal("the refused token was used again")
	}
	w.refresh("new")
	w.tick()
	if st := w.run(); st.Health != "ok" || !slices.Equal(w.taken, []string{"docA@1"}) {
		t.Fatalf("with the host's next token: %+v, took %v", st, w.taken)
	}
}

// What the owner changes on the host's side takes effect at the next look: off, authorized again, removed.
func TestSyncFollowsTheHostsAccounts(t *testing.T) {
	w := newSyncWorld(t)
	a := w.account()
	a.Enabled = false
	w.setUp(a)
	w.docs(1, "one", "docA")
	w.refresh("tok")
	w.tick()
	if len(w.open.AuthHeaders()) != 0 {
		t.Fatal("read an account that is off")
	}
	blocked := syncstore.Run{AuthorizedAt: a.AuthorizedAt, State: syncrun.State{Health: syncrun.HealthNeedsReauth, LastError: syncrun.NewFailure("gone"), Failures: 4, BackfillVersion: 3}}
	if err := w.sync.store.SaveRun(t.Context(), a.Key, blocked); err != nil {
		t.Fatal(err)
	}
	a.Enabled = true
	w.setUp(a)
	w.tick()
	if len(w.open.AuthHeaders()) != 0 {
		t.Fatal("read an account whose authorization is gone")
	}
	if st, err := w.sync.status(t.Context(), wire.ConnectorParams{}); err != nil || st.State != wire.ConnectorStateNotSignedIn {
		t.Fatalf("status %+v, %v", st, err)
	}
	a.AuthorizedAt = w.clk.Now()
	w.setUp(a)
	w.tick()
	if st := w.run(); st.Health != "ok" || st.Failures != 0 || st.LastDocs != 1 || st.BackfillVersion != 3 {
		t.Fatalf("authorized again: %+v", st)
	}
	if st, err := w.sync.status(t.Context(), wire.ConnectorParams{}); err != nil || st.State != wire.ConnectorStateOk || !st.LastSync.Equal(w.clk.Now()) {
		t.Fatalf("status %+v, %v", st, err)
	}

	a.Removed = true
	w.setUp(a)
	w.tick()
	cursors, err := w.sync.store.For(a.Key).Cursors(t.Context())
	if err != nil || len(cursors) != 0 || !w.run().LastRunAt.IsZero() {
		t.Fatalf("a removed account keeps %v, %+v, %v", cursors, w.run(), err)
	}
	index, err := w.sync.store.For(a.Key).Index(t.Context(), []string{syncread.KeyDoc + "docA"})
	if err != nil || len(index) != 1 {
		t.Fatalf("what it read is gone: %v, %v", index, err)
	}
}

// An attachment is fetched as the account that read it.
func TestSyncFetchesAttachments(t *testing.T) {
	w := newSyncWorld(t)
	w.setUp(w.account())
	w.refresh("tok")
	w.open.Handle("/open-apis/im/v1/messages/om_1/resources/img_1", func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "image/png")
		_, _ = rw.Write([]byte("picture"))
	})
	got, err := w.sync.media(t.Context(), wire.ConnectorMediaParams{Ref: "primary~a|om_1|img_1|image"})
	if err != nil || got.Mime != "image/png" || got.Data != base64.StdEncoding.EncodeToString([]byte("picture")) {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := w.sync.media(t.Context(), wire.ConnectorMediaParams{Ref: "primary~b|om_1|img_1|image"}); err == nil {
		t.Fatal("fetched for an account that is not there")
	}
}

func TestSyncUsesConfiguredBindingInCleanEnvironment(t *testing.T) {
	w := newSyncWorld(t)
	t.Setenv("PERSONA_LARKSYNC_SITES", "")
	w.sync.ConfigureSites(syncread.SiteConfig{Sites: `{"primary~a":["personal.example.test"]}`})
	w.setUp(w.account())
	w.docs(1, "one", "docA")
	w.refresh("tok")
	w.tick()
	if !slices.Equal(w.taken, []string{"docA@1"}) {
		t.Fatalf("configured document was not read: %v", w.taken)
	}
}
