package larksync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncjob"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
	"github.com/nwverse/persona/server/extensions/lark/syncstore/syncstoretest"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// Two hubs read one made-up platform by one clock. One hands its sync to the extension and takes it back, the other never
// does and says what is right. The extension's side is its real scheduler over the host's storage in memory.

const (
	switchOwner = "ou_owner"
	standInID   = "example-successor" // the public id of the extension beside the hub
)

var (
	errCrashed    = errors.New("the hub ended here")
	errFenced     = errors.New("another process has the storage")
	errTokenCheck = errors.New("the token source check failed")
)

type hub struct {
	*serviceWorld
	t    *testing.T
	clk  *syncreadtest.Clock
	host *switchHost
	key  string
	// What the knowledge base has: its place in the chats, each chat's messages in the order they came, and each
	// document's revision.
	place string
	chats map[string][]string
	docs  map[string]int64

	ext *standIn
}

// switchHost is the fake host with an extension beside it, and an end that can come at any of its calls.
type switchHost struct {
	*fakeHost
	hub *hub
	// left counts the calls until the hub ends; 0 is never. after: that call still takes effect.
	left  int
	after bool
	dead  bool
	// failTakeBack makes the owner transaction fail after the successor stopped.
	failTakeBack bool
	calls        int
}

// at is one call that changes something. It says whether to do it, and what to answer.
func (h *switchHost) at() (do bool, err error) {
	if h.dead {
		return false, errCrashed
	}
	h.calls++
	if h.left > 0 {
		if h.left--; h.left == 0 {
			h.dead = true
			return h.after, errCrashed
		}
	}
	return true, nil
}

func (h *switchHost) PutSetting(ctx context.Context, key string, v any) error {
	do, err := h.at()
	if !do {
		return err
	}
	return errors.Join(h.fakeHost.PutSetting(ctx, key, v), err)
}

func (h *switchHost) SyncStore() larksyncwire.Store { return switchStore{h.hub.store, h} }

func (h *switchHost) SyncSuccessor(context.Context) (Successor, error) {
	if h.hub.ext == nil {
		return nil, errNoSuccessor
	}
	return h.hub.ext, nil
}

type switchStore struct {
	*memSyncStore
	h *switchHost
}

func (s switchStore) HandOverLarkSync(ctx context.Context, held capabilitywire.Tenure, to capabilitywire.SuccessorID, check larksyncwire.Saved) (capabilitywire.Tenure, error) {
	do, err := s.h.at()
	if !do {
		return capabilitywire.Tenure{}, err
	}
	next, err2 := s.memSyncStore.HandOverLarkSync(ctx, held, to, check)
	return next, errors.Join(err, err2)
}

func (s switchStore) TakeBackLarkSync(ctx context.Context, held capabilitywire.Tenure, fill func(larksyncwire.Saved) error, check larksyncwire.Saved) (capabilitywire.Tenure, error) {
	if s.h.failTakeBack {
		return capabilitywire.Tenure{}, errCrashed
	}
	do, err := s.h.at()
	if !do {
		return capabilitywire.Tenure{}, err
	}
	next, err2 := s.memSyncStore.TakeBackLarkSync(ctx, held, fill, check)
	return next, errors.Join(err, err2)
}

// standIn is the extension as the host runs it: one process at a time may write its storage.
type standIn struct {
	hub     *hub
	storage *syncstoretest.Records
	process int
	job     *syncjob.Sync // nil while it does not run
	// verifyErr makes the pre-handover token check fail without changing anything.
	verifyErr error
	verifies  int
	// stopErr is answered after the process ended, as when its storage cannot be bound. startErr is answered by every
	// start. Neither ends the hub.
	stopErr, startErr error
	starts            int
}

func (e *standIn) VerifyToken(context.Context) (capabilitywire.SuccessorID, error) {
	e.verifies++
	return standInID, e.verifyErr
}

func (e *standIn) Stop(context.Context) (capabilitywire.Records, error) {
	do, err := e.hub.host.at()
	if do {
		e.process++
		e.job = nil
	}
	return wireProcess{process{e.storage, e, e.process, true}}, errors.Join(err, e.stopErr)
}

func (e *standIn) Start(context.Context) (capabilitywire.Records, error) {
	e.starts++
	if e.startErr != nil {
		return nil, e.startErr
	}
	do, err := e.hub.host.at()
	if do {
		e.boot()
	}
	return wireProcess{process{e.storage, e, e.process, true}}, err
}

func (e *standIn) Records(context.Context) (capabilitywire.Records, error) {
	if e.job == nil {
		return nil, errors.New("it does not run")
	}
	return wireProcess{process{e.storage, e, e.process, true}}, nil
}

func (e *standIn) boot() {
	e.process++
	e.job = syncjob.New(hubTokens{e.hub}, e.hub.clk.Now)
	e.job.Use(process{e.storage, e, e.process, false})
}

// process is the storage as one process has it, the extension's own or the hub beside it.
type process struct {
	*syncstoretest.Records
	e  *standIn
	id int
	// byHub: the call is the hub's, and ends with it.
	byHub bool
}

func (p process) RecordsCommit(ctx context.Context, b ext.RecordBatch) (wire.RecordsCommitResult, error) {
	if p.id != p.e.process {
		return wire.RecordsCommitResult{}, errFenced
	}
	if !p.byHub {
		return p.Records.RecordsCommit(ctx, b)
	}
	do, err := p.e.hub.host.at()
	if !do {
		return wire.RecordsCommitResult{}, err
	}
	r, err2 := p.Records.RecordsCommit(ctx, b)
	return r, errors.Join(err, err2)
}

func (p process) KBList(context.Context, wire.KBListParams) (wire.KBListResult, error) {
	return wire.KBListResult{}, nil
}

func (p process) PutItems(_ context.Context, in wire.ConnectorItemsPutParams) (wire.ConnectorItemsPut, error) {
	for _, it := range in.Items {
		p.e.hub.take(it.ID, int64(it.Revision))
	}
	return wire.ConnectorItemsPut{}, nil
}

func (p process) ConnectorChanged(string, string) error { return nil }

// wireProcess adapts the test process's ext-batch commit to the host wire contract.
type wireProcess struct{ process }

func (w wireProcess) RecordsCommit(ctx context.Context, p wire.RecordsCommitParams) (wire.RecordsCommitResult, error) {
	return w.process.RecordsCommit(ctx, ext.RecordBatch{RequestID: p.RequestID, Guards: p.Guards, Ops: p.Ops})
}

// hubTokens are what the extension kept of the hub's refreshes.
type hubTokens struct{ hub *hub }

func (k hubTokens) UserToken(context.Context, string) (string, error) { return "tok", nil }
func (k hubTokens) Refused(string, string) error                      { return errors.New("refused") }

func (h *hub) take(id string, revision int64) {
	if revision < h.docs[id] {
		h.t.Errorf("document %s went back from %d to %d", id, h.docs[id], revision)
	}
	h.docs[id] = revision
}

// boot is the hub's start, after its end or at first. The extension starts with it.
func (h *hub) boot() {
	h.host.dead, h.host.left = false, 0
	svc := NewService(h.host)
	svc.userAuth, svc.now = h.ua, h.clk.Now
	svc.newSyncer = func() reader { return syncread.NewSyncer(nil, h.clk.Now) }
	h.svc = svc
	if h.ext != nil {
		h.ext.boot()
	}
}

func newHub(t *testing.T, clk *syncreadtest.Clock, url string, extension bool) *hub {
	h := &hub{serviceWorld: newServiceWorld(t), t: t, clk: clk, chats: map[string][]string{}, docs: map[string]int64{}}
	h.clock, h.store.now, h.ua.now = clk.Now(), clk.Now, clk.Now
	h.host = &switchHost{fakeHost: h.serviceWorld.host, hub: h}
	h.host.primaryApp = larksyncwire.App{AppID: "cli_primary", Domain: url, Tokens: &primaryTokens{}}
	if extension {
		h.ext = &standIn{hub: h, storage: syncstoretest.New(syncstore.Collections)}
	}
	h.boot()
	h.key, _ = h.adopt(t, larksyncwire.PrimaryBot, switchOwner, "tok", "ref", 1000*24*time.Hour)
	t.Setenv("PERSONA_LARKSYNC_SITES", fmt.Sprintf(`{%q:["personal.example.test"]}`, h.key))
	h.edit(func(b *syncBinding) { b.Tier = larksyncwire.TierFull })
	return h
}

func (h *hub) edit(fn func(*syncBinding)) {
	h.t.Helper()
	if _, err := h.svc.change(h.t.Context(), func(st *syncState) error { fn(st.binding(h.key)); return nil }); err != nil {
		h.t.Fatal(err)
	}
}

// owner is who has the sync. The record names the extension exactly while that is the owner.
func (h *hub) owner() capabilitywire.Owner {
	h.t.Helper()
	h.store.lmu.Lock()
	defer h.store.lmu.Unlock()
	now := h.store.tenureLocked()
	if want := map[capabilitywire.Owner]capabilitywire.SuccessorID{capabilitywire.OwnerExtension: standInID}[now.Owner]; now.Extension != want {
		h.t.Fatalf("the owner is %s of %q, want %q", now.Owner, now.Extension, want)
	}
	return now.Owner
}

// rests: the extension has the sync and no account to read.
func (h *hub) rests() bool {
	return h.owner() == capabilitywire.OwnerExtension && len(h.ext.storage.Colls["accounts"]) == 0
}

// look is one look of every scheduler there is, and the knowledge base's after it.
func (h *hub) look() {
	h.t.Helper()
	if h.ext != nil && h.ext.job != nil {
		if err := h.ext.job.Tick(h.t.Context()); err != nil {
			h.t.Fatal(err)
		}
	}
	h.svc.tickOnce(h.t.Context()) // after the extension's: it takes over how its runs went
	h.pull()
}

func (h *hub) pull() {
	h.t.Helper()
	extension := h.owner() == capabilitywire.OwnerExtension
	if extension && h.ext.job == nil {
		return // no connector
	}
	for more := true; more; {
		var batches []connectorwire.ChatBatch
		var err error
		if extension {
			params, _ := json.Marshal(wire.ConnectorChangesParams{Contribution: larksyncwire.ConnectorID, Cursor: h.place, Limit: 3})
			answer, callErr := h.ext.job.Handler()(h.t.Context(), "archive.changes", params)
			if callErr != nil {
				h.t.Fatal(callErr)
			}
			r := answer.(wire.ConnectorChangesResult)
			raw, _ := json.Marshal(r.Batches)
			h.place, more, err = r.Next, r.More, json.Unmarshal(raw, &batches)
		} else {
			batches, h.place, more, err = h.svc.Connector().(connectorwire.Archive).Changes(h.t.Context(), h.place, 3)
		}
		if err != nil {
			h.t.Fatal(err)
		}
		for _, b := range batches {
			for _, m := range b.Messages {
				if slices.Contains(h.chats[b.Chat.ID], m.ID) {
					h.t.Fatalf("message %s came twice", m.ID)
				}
				h.chats[b.Chat.ID] = append(h.chats[b.Chat.ID], m.ID)
			}
		}
	}
	if !extension {
		items, err := h.svc.Connector().(interface{ ItemSource() kbwire.ItemSource }).ItemSource().Items(h.t.Context())
		if err != nil {
			h.t.Fatal(err)
		}
		for _, it := range items {
			h.take(it.ID, it.Revision)
		}
	}
}

// holds is a digest of what the sync's owner has stored.
func (h *hub) holds() string {
	h.t.Helper()
	var d syncstore.Digest
	var err error
	if h.owner() == capabilitywire.OwnerExtension {
		err = syncstore.New(process{h.ext.storage, h.ext, h.ext.process, false}, h.clk.Now).Read(h.t.Context(), &d)
	} else {
		err = h.store.ReadLarkSync(h.t.Context(), fromHub{&d})
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return d.String()
}

// platform is what there is to read. It grows by itself with every step.
type platform struct {
	clk      *syncreadtest.Clock
	open     *syncreadtest.Open
	messages map[string][]map[string]any
	docs     map[string]int // revision
	n        int
}

func newPlatform(t *testing.T) *platform {
	t.Setenv("PERSONA_TEST_LARKSYNC_UNTHROTTLED", "1")
	p := &platform{clk: syncreadtest.NewClock(), messages: map[string][]map[string]any{}, docs: map[string]int{}}
	p.open = syncreadtest.NewOpen(t, p.clk)
	syncreadtest.EmptyDocs(p.open)
	p.open.Data("/open-apis/search/v2/message", map[string]any{"items": []any{}})
	p.open.Handle("/open-apis/im/v1/chats", func(w http.ResponseWriter, _ *http.Request) {
		var items []any
		for _, id := range slices.Sorted(maps.Keys(p.messages)) {
			items = append(items, map[string]any{"chat_id": id, "name": "Chat " + id, "chat_mode": "group"})
		}
		syncreadtest.WriteData(w, map[string]any{"items": items})
	})
	p.open.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		var items []any
		for _, m := range p.messages[r.URL.Query().Get("container_id")] {
			at := fmt.Sprint(m["create_time"])
			if at[:len(at)-3] >= r.URL.Query().Get("start_time") {
				items = append(items, m)
			}
		}
		syncreadtest.WriteData(w, map[string]any{"items": items})
	})
	return p
}

func (p *platform) say(chat string) {
	p.n++
	text := fmt.Sprintf("message %d", p.n)
	if p.n%3 == 0 {
		text += " with a \x00 in it"
	}
	content, _ := json.Marshal(map[string]string{"text": text})
	p.messages[chat] = append(p.messages[chat], map[string]any{"message_id": fmt.Sprintf("om_%d", p.n), "chat_id": chat, "msg_type": "text",
		"create_time": syncreadtest.MsgTime(p.clk.Now().Add(-time.Minute)), "sender": map[string]string{"id": "ou_peer", "sender_type": "user"},
		"body": map[string]string{"content": string(content)}})
}

func (p *platform) write(doc string) {
	p.docs[doc]++
	syncreadtest.DocxDoc(p.open, doc, p.docs[doc], fmt.Sprintf("%s at %d \x00", doc, p.docs[doc]))
	var files []any
	for _, d := range slices.Sorted(maps.Keys(p.docs)) {
		files = append(files, map[string]any{"token": d, "name": "T " + d, "type": "docx", "url": "https://personal.example.test/docx/" + d,
			"modified_time": syncreadtest.Secs(p.clk.Now()), "owner_id": switchOwner})
	}
	p.open.Data("/open-apis/drive/v1/files", map[string]any{"files": files})
}

// same fails unless the hub that switched has all that the other one has, and nothing twice.
func same(t *testing.T, when string, got, want *hub) {
	t.Helper()
	if g, w := fmt.Sprint(got.chats, got.docs), fmt.Sprint(want.chats, want.docs); g != w {
		t.Fatalf("%s: the knowledge base has\n%s\nwithout a switch\n%s", when, g, w)
	}
	if g, w := got.holds(), want.holds(); g != w {
		t.Fatalf("%s: stored %s, without a switch %s", when, g, w)
	}
	g, err1 := json.Marshal(got.binding(t, got.key).State)
	w, err2 := json.Marshal(want.binding(t, want.key).State)
	if err1 != nil || err2 != nil || string(g) != string(w) {
		t.Fatalf("%s: the account is\n%s\nwithout a switch\n%s", when, g, w)
	}
	gb, wb := got.binding(t, got.key), want.binding(t, want.key)
	if g, w := fmt.Sprintf("%+v %+v", gb.FullSync, gb.IncrementalSync), fmt.Sprintf("%+v %+v", wb.FullSync, wb.IncrementalSync); g != w {
		t.Fatalf("%s: its health is\n%s\nwithout a switch\n%s", when, g, w)
	}
}

// The sync goes to the extension and comes back. At every point the content, the cursors, the index, the sequence, the
// account's schedule and its health are what they are on a hub that never switched.
func TestTheSyncGoesAndComesBack(t *testing.T) {
	p := newPlatform(t)
	moved, stayed := newHub(t, p.clk, p.open.URL, true), newHub(t, p.clk, p.open.URL, false)
	step := func(name string, d time.Duration) {
		t.Helper()
		p.clk.Advance(d)
		p.say("oc_a")
		p.say("oc_b")
		p.write("docA")
		moved.look()
		stayed.look()
		same(t, name, moved, stayed)
	}
	step("before", 0)
	step("a chat run", 20*time.Minute)
	if err := moved.svc.HandOver(t.Context()); err != nil {
		t.Fatal(err)
	}
	commits := moved.store.commits
	same(t, "handed over", moved, stayed)
	step("the extension's chat run", 20*time.Minute)
	step("its daily run", 24*time.Hour)
	p.write("docB")
	step("another", 24*time.Hour)
	if moved.store.commits != commits || moved.owner() != capabilitywire.OwnerExtension {
		t.Fatalf("the built-in stored %d runs beside the extension", moved.store.commits-commits)
	}

	// The hub has not seen how the last run went when the sync comes back, nor the knowledge base what it read.
	p.clk.Advance(20 * time.Minute)
	p.say("oc_a")
	if err := moved.ext.job.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	stayed.look()
	if err := moved.svc.TakeBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	moved.pull()
	same(t, "taken back", moved, stayed)
	runs := moved.ext.storage.Commits
	step("the built-in's chat run", 20*time.Minute)
	step("its daily run again", 24*time.Hour)
	if moved.ext.storage.Commits != runs || moved.owner() != capabilitywire.OwnerBuiltin {
		t.Fatalf("the extension stored %d commits beside the built-in", moved.ext.storage.Commits-runs)
	}
	if err := moved.svc.HandOver(t.Context()); err != nil {
		t.Fatal(err)
	}
	step("handed over again", 20*time.Minute)
	// Each message was told of once, by whichever side stored it.
	ids := func(h *hub) (out []string) {
		for _, m := range h.host.larkMessages {
			out = append(out, m.ID)
		}
		slices.Sort(out)
		return out
	}
	if g, w := ids(moved), ids(stayed); !slices.Equal(g, w) {
		t.Fatalf("told of %v, without a switch of %v", g, w)
	}
	if len(moved.chats["oc_a"]) != 9 || moved.docs["docA"] != 7 {
		t.Fatalf("the test read little: %v %v", moved.chats, moved.docs)
	}
}

// The hub may end at any call of a switch or of the way back. Then at most one side writes, the owner is the one before
// or the one after, and asking again ends as if nothing had happened.
func TestTheSyncChangesHandsOnceWhereverTheHubEnds(t *testing.T) {
	p := newPlatform(t)
	ended, rested, unused := map[string]int{}, 0, 0
	rapid.Check(t, func(rt *rapid.T) {
		p.messages, p.docs, p.n = map[string][]map[string]any{}, map[string]int{}, 0
		syncreadtest.EmptyDocs(p.open)
		moved, stayed := newHub(t, p.clk, p.open.URL, true), newHub(t, p.clk, p.open.URL, false)
		live := func() {
			if rapid.Bool().Draw(rt, "write") {
				p.write(rapid.SampledFrom([]string{"docA", "docB"}).Draw(rt, "doc"))
			}
			p.say(rapid.SampledFrom([]string{"oc_a", "oc_b"}).Draw(rt, "chat"))
			moved.look()
			stayed.look()
			p.clk.Advance(rapid.SampledFrom([]time.Duration{5 * time.Minute, 20 * time.Minute, 26 * time.Hour}).Draw(rt, "wait"))
		}
		if rapid.Bool().Draw(rt, "used before") {
			live()
		} else {
			unused++ // the first message or document there ever is may be the extension's to store
		}
		for range rapid.IntRange(1, 4).Draw(rt, "switches") {
			from, name, change := moved.owner(), "hand over", moved.svc.HandOver
			if from == capabilitywire.OwnerExtension {
				name, change = "take back", moved.svc.TakeBack
			}
			moved.host.left, moved.host.after = rapid.IntRange(0, 14).Draw(rt, "ends at"), rapid.Bool().Draw(rt, "after the call")
			err := change(t.Context())
			moved.host.left = 0
			if moved.host.dead {
				ended[fmt.Sprintf("%s, owner %s", name, map[bool]string{true: "kept", false: "changed"}[moved.owner() == from])]++
				moved.boot()
				p.clk.Advance(20 * time.Minute)
				p.say("oc_a")
				if moved.rests() {
					// The owner was saved and the extension not let in, or let out: neither side does anything by itself.
					rested++
					tables, records := moved.store.commits, moved.ext.storage.Commits
					moved.look()
					if moved.store.commits != tables || moved.ext.storage.Commits != records {
						rt.Fatal("a side stored something without being asked")
					}
				} else {
					moved.look()
					stayed.look()
					same(t, name+", cut short", moved, stayed)
				}
				// Nothing went back or on by itself. The same is asked for again, or the opposite.
				again := moved.svc.HandOver
				if (from == capabilitywire.OwnerExtension) != rapid.Bool().Draw(rt, "change of mind") {
					again = moved.svc.TakeBack
				}
				err = again(t.Context())
			}
			if err != nil {
				rt.Fatalf("%s: %v", name, err)
			}
			live()
			live()
			same(t, name, moved, stayed)
		}
	})
	for _, want := range []string{"hand over, owner kept", "hand over, owner changed", "take back, owner kept", "take back, owner changed"} {
		if ended[want] == 0 {
			t.Errorf("no case ended there: %s (%v)", want, ended)
		}
	}
	if rested == 0 {
		t.Error("no case left the sync resting")
	}
	if unused == 0 {
		t.Error("no case began with a sync that never stored anything")
	}
	t.Logf("ended: %v, resting after %d, never used before %d", ended, rested, unused)
}

// What cannot be handed over stays, and goes on as before.
func TestTheSyncStaysWhenItCannotGo(t *testing.T) {
	p := newPlatform(t)
	for _, c := range []struct {
		name  string
		spoil func(h *hub)
		want  error
	}{
		{"no verified extension", func(h *hub) { h.ext = nil }, errNoSuccessor},
		{"the app's secret is still here", func(h *hub) { h.host.primaryApp.Tokens, h.host.primaryApp.AppSecret = nil, "secret" }, errNoSuccessor},
		{"an account of a separate sync app", func(h *hub) {
			h.addSyncBot(t, "bsync", "cli_sync", larksyncwire.TierDocs)
			h.adopt(t, "bsync", "ou_other", "tok", "ref", time.Hour)
		}, errOtherApp},
		{"a run is under way", func(h *hub) { h.svc.claimRun(h.key) }, errRunning},
		{"the pre-handover token check fails", func(h *hub) { h.ext.verifyErr = errTokenCheck }, errTokenCheck},
		{"a value too large for a record's key", func(h *hub) {
			h.store.index["feishu_doc:"+strings.Repeat("x", 300)] = larksyncwire.IndexRecord{Key: "feishu_doc:" + strings.Repeat("x", 300)}
		}, syncstore.ErrTooLarge},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHub(t, p.clk, p.open.URL, true)
			h.look()
			ext, before := h.ext, h.holds()
			c.spoil(h)
			if c.name != "a value too large for a record's key" && h.holds() != before {
				t.Fatal("the test changed what is stored")
			}
			before = h.holds()
			if err := h.svc.HandOver(t.Context()); !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			if h.owner() != capabilitywire.OwnerBuiltin || h.holds() != before || ext.storage.Commits != 0 || ext.job == nil {
				t.Fatalf("owner %s, %d commits, runs %v", h.owner(), ext.storage.Commits, ext.job != nil)
			}
			if c.name == "the pre-handover token check fails" && ext.verifies != 1 {
				t.Fatalf("the token check ran %d times, want 1", ext.verifies)
			}
		})
	}
}

// A sync over the extension's whole storage is refused before anything is written there.
func TestTheSyncStaysWhenItIsTooLarge(t *testing.T) {
	p := newPlatform(t)
	h := newHub(t, p.clk, p.open.URL, true)
	body := larksyncwire.OutboxPayload(`"` + strings.Repeat("x", 4<<20) + `"`)
	for i := range 230 {
		h.store.outbox = append(h.store.outbox, larksyncwire.OutboxRow{Seq: int64(i + 1), Kind: larksyncwire.OutboxDoc, CanonicalKey: "k", Payload: body})
	}
	if err := h.svc.HandOver(t.Context()); !errors.Is(err, syncstore.ErrTooLarge) {
		t.Fatal(err)
	}
	if h.owner() != capabilitywire.OwnerBuiltin || h.ext.storage.Commits != 0 || h.ext.job == nil {
		t.Fatalf("owner %s, %d commits", h.owner(), h.ext.storage.Commits)
	}
	p.say("oc_a")
	h.look()
	if len(h.chats["oc_a"]) != 1 {
		t.Fatal("the built-in does not go on")
	}
}

// Only the hub learns that an authorization is gone. What the extension's runs say does not hide it, and a run under an
// earlier authorization says nothing about the new one.
func TestALostGrantShowsBesideTheExtension(t *testing.T) {
	p := newPlatform(t)
	h := newHub(t, p.clk, p.open.URL, true)
	h.look()
	if err := h.svc.HandOver(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.edit(func(b *syncBinding) {
		b.Health, b.LastError = larksyncwire.HealthNeedsReauth, syncrun.NewFailure("gone")
	})
	p.clk.Advance(20 * time.Minute)
	h.look()
	if b := h.binding(t, h.key); b.Health != larksyncwire.HealthNeedsReauth || b.LastError.Detail != "gone" {
		t.Fatalf("%s %q", b.Health, b.LastError)
	}
	h.edit(func(b *syncBinding) {
		b.AuthorizedAt = p.clk.Now()
		b.Health, b.LastError = larksyncwire.HealthOK, syncrun.NewFailure("")
		b.NextRunAt = p.clk.Now()
	})
	ran := h.binding(t, h.key).LastRunAt
	h.svc.tickOnce(t.Context())
	if b := h.binding(t, h.key); !b.NextRunAt.Equal(p.clk.Now()) || !b.LastRunAt.Equal(ran) {
		t.Fatalf("the old authorization's run replaced the new one's schedule: %+v", b.State)
	}
	h.look()
	if b := h.binding(t, h.key); !b.LastRunAt.Equal(p.clk.Now()) || b.Health != larksyncwire.HealthOK {
		t.Fatalf("under the new authorization: %+v", b.State)
	}
}

// A run that began before the switch and ends after the copy cannot get lost: the switch is refused, or the run is.
func TestALateRunMeetsTheSwitch(t *testing.T) {
	p := newPlatform(t)
	h := newHub(t, p.clk, p.open.URL, true)
	p.say("oc_a")
	h.look()
	held, err := h.store.LarkSyncTenure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	late := func(id string) error {
		return h.store.CommitLarkSyncRun(t.Context(), held, h.key, map[string]string{"drive": id}, nil,
			[]larksyncwire.OutboxRow{{Kind: larksyncwire.OutboxDoc, CanonicalKey: id, Payload: larksyncwire.OutboxPayload(`{"kind":"docs","id":"` + id + `"}`)}})
	}
	// Another hub's process of the same database stores a run after the copy and before the owner.
	h.host.fakeHost.syncStore = h.store
	h.ext.storage.Before = func(commit int) {
		if h.svc.claimRun(h.key) != nil {
			t.Error("a run may start while the sync is copied")
		}
		if commit == 1 {
			if err := late("late"); err != nil {
				t.Error(err)
			}
		}
	}
	if err := h.svc.HandOver(t.Context()); !errors.Is(err, errChanged) || h.owner() != capabilitywire.OwnerBuiltin {
		t.Fatalf("%v, owner %s: the late run is lost", err, h.owner())
	}
	if h.ext.job == nil {
		t.Fatal("the extension, which trades the tokens, stays stopped after a refusal")
	}
	h.look() // the built-in goes on
	h.ext.storage.Before = nil
	if err := h.svc.HandOver(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := late("later"); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("a run after the switch: %v", err)
	}
	if err := h.svc.TakeBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := late("latest"); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("a run of the earlier tenure after the way back: %v", err)
	}
	if n := len(h.store.outboxOf("late")); n != 1 {
		t.Fatalf("%d late rows", n)
	}
}

// The extension's process that the way back stopped may still be at a run. It cannot store it any more.
func TestTheStoppedExtensionCannotWrite(t *testing.T) {
	p := newPlatform(t)
	h := newHub(t, p.clk, p.open.URL, true)
	h.look()
	if err := h.svc.HandOver(t.Context()); err != nil {
		t.Fatal(err)
	}
	old := h.ext.job
	if err := h.svc.TakeBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := h.holds()
	p.say("oc_a")
	p.clk.Advance(26 * time.Hour)
	_ = syncstore.New(process{h.ext.storage, h.ext, h.ext.process, false}, p.clk.Now).SetAccounts(t.Context(), []syncstore.Account{{Key: h.key, BotID: "primary",
		AccountID: "feishu:t1:ou_owner", Tier: larksyncwire.TierFull, Domain: p.open.URL, Enabled: true}}, nil)
	commits := h.ext.storage.Commits
	_ = old.Tick(t.Context())
	if h.ext.storage.Commits != commits || h.holds() != before {
		t.Fatalf("the stopped process stored %d commits", h.ext.storage.Commits-commits)
	}
}

// Once the extension owner is saved but no successor is installed, the scheduler must skip quietly: the shared
// errNoSuccessor sentinel is recognized and must not produce an error log every five minutes.
func TestNoSuccessorQuietlySkipsBesideTheExtension(t *testing.T) {
	p := newPlatform(t)
	h := newHub(t, p.clk, p.open.URL, true)
	h.look()
	if err := h.svc.HandOver(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.owner() != capabilitywire.OwnerExtension {
		t.Fatalf("owner after handover = %s", h.owner())
	}
	h.ext = nil // the successor plugin is gone (uninstalled)
	if err := h.svc.attend(t.Context()); !errors.Is(err, errNoSuccessor) {
		t.Fatalf("attend without a successor = %v, want errNoSuccessor", err)
	}
	h.host.logs = nil
	h.svc.tickOnce(t.Context())
	for _, line := range h.host.logged() {
		if strings.Contains(line, "beside the extension") || strings.Contains(line, "no verified extension") {
			t.Fatalf("the expected skip must not log an error: %q", line)
		}
	}
}

// A failed TakeBack after the process stopped must start the successor again, so the app-token provider stays up
// while the owner is still the extension.
func TestTakeBackFailureRestartsTokenProcess(t *testing.T) {
	p := newPlatform(t)
	h := newHub(t, p.clk, p.open.URL, true)
	h.look()
	if err := h.svc.HandOver(t.Context()); err != nil {
		t.Fatal(err)
	}
	ext := h.ext
	before := ext.process
	h.host.failTakeBack = true
	if err := h.svc.TakeBack(t.Context()); err == nil {
		t.Fatal("want the owner transaction failure")
	}
	h.host.failTakeBack = false
	if ext.process <= before+1 {
		t.Fatalf("the successor was stopped (%d) but not restarted after the failed takeback (process=%d)", before, ext.process)
	}
	if ext.job == nil {
		t.Fatal("the token-trading process did not come back")
	}
	if h.owner() != capabilitywire.OwnerExtension {
		t.Fatalf("owner must stay extension until the transaction commits, got %s", h.owner())
	}
	// Once restarted, the way back succeeds and the built-in owner is saved.
	if err := h.svc.TakeBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.owner() != capabilitywire.OwnerBuiltin {
		t.Fatalf("owner after takeback = %s", h.owner())
	}
}

// Whatever fails after the process ended, the extension is started again exactly once and the owner stays: it trades the
// app's tokens under either owner.
func TestAFailedSwitchStartsTheExtensionOnce(t *testing.T) {
	p := newPlatform(t)
	errStorage, errStart := errors.New("the storage cannot be bound"), errors.New("it does not start")
	for _, c := range []struct {
		name  string
		back  bool
		spoil func(h *hub)
		want  error
		owner capabilitywire.Owner
		runs  bool
	}{
		{"hand over, stop", false, func(h *hub) { h.ext.stopErr = errStorage }, errStorage, capabilitywire.OwnerBuiltin, true},
		{"take back, stop", true, func(h *hub) { h.ext.stopErr = errStorage }, errStorage, capabilitywire.OwnerExtension, true},
		{"take back, owner", true, func(h *hub) { h.host.failTakeBack = true }, errCrashed, capabilitywire.OwnerExtension, true},
		{"take back, start after the owner is saved", true, func(h *hub) { h.ext.startErr = errStart }, errStart, capabilitywire.OwnerBuiltin, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHub(t, p.clk, p.open.URL, true)
			h.look()
			change := h.svc.HandOver
			if c.back {
				if err := h.svc.HandOver(t.Context()); err != nil {
					t.Fatal(err)
				}
				change = h.svc.TakeBack
			}
			c.spoil(h)
			h.ext.starts = 0
			if err := change(t.Context()); !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			if h.ext.starts != 1 || (h.ext.job != nil) != c.runs || h.owner() != c.owner {
				t.Fatalf("started %d times, runs %v, owner %s", h.ext.starts, h.ext.job != nil, h.owner())
			}
		})
	}
}
