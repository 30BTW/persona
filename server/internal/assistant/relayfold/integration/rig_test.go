package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	relayKey  = "assistant.relay"
	rowPrefix = relayKey + ".conv:"
	// receiptKept is how long a node answers a repeated once_id with the first send's receipt (sessionexec.relayTTL).
	receiptKept = 30 * time.Minute
)

// full says that the runner asked for every drill, about 18 minutes of them. The ordinary tests run one of each sort:
// an approval result and an answer (sample), a quiet message cut between its saves, a supervision signal gone stale.
var full = os.Getenv("DRILL_FULL") == "1"

func needsRunner(t *testing.T) {
	t.Helper()
	if !full {
		t.Skip("only in the full drill: run scripts/test/relay_crash_drill.py")
	}
}

type clock struct{ ahead atomic.Int64 }

func (c *clock) Now() time.Time          { return time.Now().Add(time.Duration(c.ahead.Load())) }
func (c *clock) Advance(d time.Duration) { c.ahead.Add(int64(d)) }

// node is the computer the conversations run on. It outlives the managers. took is the truth the drill counts by: what
// the receiving conversation was really given, whatever a manager can read of it.
type node struct {
	clock *clock

	mu       sync.Mutex
	sessions []proto.Session
	receipts map[string]time.Time
	took     map[string][]proto.Item
	repeats  int           // sends answered from a kept receipt
	lag      time.Duration // how late the transcript shows a line
	unread   bool          // reading the transcript fails, sending works
	away     bool          // the computer is offline: nothing is answered
	reads    int
	onRead   func() // as a transcript is asked for, before the answer
	pushes   []assistant.NotifyRequest
	cards    []proto.Interaction              // as the apps last saw them
	later    bool                             // a send is answered "queued": the conversation takes it up some time, if at all
	refuse   func(session, text string) error // a refusal for good, before anything is taken
	onSend   func(session, text string) bool  // before a send is taken; false: the node never gets it
	onTaken  func(session, text string) error
}

func newNode(c *clock) *node {
	n := &node{clock: c, receipts: map[string]time.Time{}, took: map[string][]proto.Item{}}
	for _, id := range []string{"conv_main", "side"} {
		n.sessions = append(n.sessions, proto.Session{SessionID: id, MachineID: "server", Title: id, Assistant: true, Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: c.Now()})
	}
	return n
}

// restart is the node process starting again: it no longer knows which messages it took.
func (n *node) restart() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.receipts = map[string]time.Time{}
}

func (n *node) set(f func()) { n.mu.Lock(); defer n.mu.Unlock(); f() }

func (n *node) list() []proto.Session {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.sessions)
}

func (n *node) status(id, status string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range n.sessions {
		if n.sessions[i].SessionID == id {
			n.sessions[i].Status, n.sessions[i].UpdatedAt = status, n.clock.Now()
		}
	}
}

// arrived is how often conversation id was given a message containing mark.
func (n *node) arrived(id, mark string) (count int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, it := range n.took[id] {
		if strings.Contains(it.Text, mark) {
			count++
		}
	}
	return count
}

func (n *node) call(method string, params json.RawMessage) (json.RawMessage, error) {
	var in struct {
		SessionID   string `json:"session_id"`
		Text        string `json:"text"`
		OnceID      string `json:"once_id"`
		ClientMsgID string `json:"client_msg_id"`
	}
	_ = json.Unmarshal(params, &in)
	n.mu.Lock()
	away := n.away && in.SessionID != ""
	n.mu.Unlock()
	if away && method != assistant.DeviceSessionGet {
		return nil, &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the computer is not connected"}
	}
	switch method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "server", Name: "server", Online: true, Reachable: true}}})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": n.list()})
	case assistant.DeviceSessionGet:
		for _, c := range n.list() {
			if c.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": c, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistant.DeviceSessionItems:
		n.mu.Lock()
		during := n.onRead
		n.mu.Unlock()
		if during != nil {
			during()
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		n.reads++
		if n.unread {
			return nil, &rpc.Error{Code: "internal", Message: "the transcript is not loaded yet"}
		}
		items := []proto.Item{}
		for _, it := range n.took[in.SessionID] {
			if !it.TS.Add(n.lag).After(n.clock.Now()) {
				items = append(items, it)
			}
		}
		return json.Marshal(map[string]any{"items": items})
	case assistant.DeviceSessionSend, assistant.DeviceSessionSendOnce, assistantwire.DeviceAssistantSend:
		n.mu.Lock()
		before, after, refuse, later := n.onSend, n.onTaken, n.refuse, n.later
		n.mu.Unlock()
		if refuse != nil {
			if err := refuse(in.SessionID, in.Text); err != nil {
				return nil, err
			}
		}
		if before != nil {
			if !before(in.SessionID, in.Text) {
				return nil, rpc.ErrClosed
			}
		}
		if later {
			return json.RawMessage(`{"ok":true,"queued":true}`), nil
		}
		once := in.OnceID
		if once == "" {
			once = in.ClientMsgID
		}
		n.mu.Lock()
		if at, ok := n.receipts[once]; ok && once != "" && n.clock.Now().Sub(at) < receiptKept {
			n.repeats++
			n.mu.Unlock()
			return json.RawMessage(`{"ok":true}`), nil
		}
		n.receipts[once] = n.clock.Now()
		// Without a client_msg_id, as a runtime with no input receipt writes the line: the manager knows it by its text.
		n.took[in.SessionID] = append(n.took[in.SessionID], proto.Item{Seq: len(n.took[in.SessionID]) + 1, Role: "user", Kind: proto.KindText, Text: in.Text, TS: n.clock.Now(), ClientMsgID: in.ClientMsgID})
		n.mu.Unlock()
		if after != nil {
			if err := after(in.SessionID, in.Text); err != nil {
				return nil, err
			}
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

// What a save does when a test makes it fail.
const (
	saveRefused = "refused"     // the database reports an error and nothing is written
	saveUnheard = "unheard"     // it is committed and the answer is lost
	saveCut     = "process cut" // the process is stopped just before it
)

// errSave is what a Postgres that is restarting answers, which the manager may try again.
var errSave error = &pgconn.PgError{Severity: "FATAL", Code: "57P03", Message: "the database system is starting up"}

// process is one manager: its own connections, and an end nothing it still runs can get past.
type process struct {
	*repositorystore.Store // what the assistant saves goes through the three methods below
	t                      *testing.T
	node                   *node
	svc                    *assistant.Service
	pg                     *db.DB
	fence                  *fence // what it sends ends with its writer lease; nil without one
	dead                   atomic.Bool
	calls                  atomic.Int64
	save                   atomic.Pointer[func(key string, value any) string]
}

// kill is the process gone at this instant: no more calls out, no more writes, nothing flushed.
func (p *process) kill() {
	if p.dead.CompareAndSwap(false, true) {
		go p.pg.Close() // waits for the statement under way, as the server would finish it
	}
}

func (p *process) onSave(f func(key string, value any) string) { p.save.Store(&f) }

// nodeRequest is what a node asks of the manager; a stopped one answers nothing.
func (p *process) nodeRequest(ctx context.Context, method string, params any) (any, error) {
	raw, _ := json.Marshal(params)
	reply, _, err := p.svc.NodeRequest(ctx, "server", method, raw)
	return reply, err
}

func (p *process) saves(key string, value any) (how string, err error) {
	if p.dead.Load() {
		return "", errSave
	}
	if f := p.save.Load(); f != nil {
		how = (*f)(key, value)
	}
	switch how {
	case saveCut:
		p.kill()
		return how, errSave
	case saveRefused:
		return how, errSave
	}
	return how, nil
}

func (p *process) PutSetting(ctx context.Context, key string, value any) error {
	how, err := p.saves(key, value)
	if err != nil {
		return err
	}
	if err = p.Store.PutSetting(ctx, key, value); err == nil && how == saveUnheard {
		err = errSave
	}
	return err
}

func (p *process) CompareSettingRevision(ctx context.Context, key string, rev int64, value any) (int64, bool, error) {
	how, err := p.saves(key, value)
	if err != nil {
		return 0, false, err
	}
	next, saved, err := p.Store.CompareSettingRevision(ctx, key, rev, value)
	if err == nil && how == saveUnheard {
		return 0, false, errSave
	}
	return next, saved, err
}

func (p *process) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	unheard := false
	for key, value := range values {
		how, err := p.saves(key, value)
		if err != nil {
			return nil, false, err
		}
		unheard = unheard || how == saveUnheard
	}
	next, saved, err := p.Store.CompareSettingsRevisions(ctx, expected, values)
	if err == nil && unheard {
		return nil, false, errSave
	}
	return next, saved, err
}

// DeleteRelayLaterItems takes quiet messages off their table; its saves count as key "later".
func (p *process) DeleteRelayLaterItems(ctx context.Context, ids []int64, keys []string) error {
	if _, err := p.saves("later", ids); err != nil {
		return err
	}
	return p.Store.DeleteRelayLaterItems(ctx, ids, keys)
}

func (p *process) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	p.calls.Add(1)
	defer p.calls.Add(1)
	if p.dead.Load() {
		return nil, rpc.ErrClosed
	}
	out, err := p.node.call(call.Method, call.Params)
	if p.dead.Load() {
		return nil, rpc.ErrClosed // stopped during the call: nobody hears the answer
	}
	return out, err
}

func (p *process) NotifyRequest(_ context.Context, r assistant.NotifyRequest) (assistant.NotifyResult, error) {
	if !p.dead.Load() {
		p.node.set(func() { p.node.pushes = append(p.node.pushes, r) })
	}
	return assistant.NotifyResult{}, nil
}

func (*process) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en", Owner: "owner", Assistant: assistant.Placement{MachineID: "server"}}, nil
}
func (*process) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*process) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*process) Broadcast(context.Context, assistant.Broadcast) {}
func (p *process) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	p.node.set(func() { p.node.cards = snap.Interactions })
	return assistant.SnapshotResult{}, nil
}
func (*process) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*process) Tell(string, any) error                                   { return nil }

// rig is one database, one node, and the managers that follow each other on them.
type rig struct {
	t          *testing.T
	dsn        string
	pg         *db.DB // the test's own reads
	clock      *clock
	node       *node
	p          *process
	seen       string                             // the card a drill is about
	fleet      bool                               // the manager knows the node itself, not only through the hub
	hookCard   proto.Interaction                  // the card an Agent's hook asks for
	toldFailed bool                               // the owner heard that their answer was not taken
	allowed    atomic.Int64                       // how often that hook was told to go ahead
	failed     atomic.Int64                       // the saves a drill made fail
	hook       func(key string, value any) string // what the saves of the next manager do, from its start
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set: run scripts/test/relay_crash_drill.py")
	}
	r := &rig{t: t, dsn: dsn, clock: &clock{}}
	r.pg = r.open()
	if err := r.pg.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.node = newNode(r.clock)
	r.seed("assistant", map[string]any{"machine_id": "server", "main": "conv_main"})
	return r
}

func (r *rig) open() *db.DB {
	r.t.Helper()
	pg, err := db.Open(context.Background(), r.dsn, db.AllSets)
	if err != nil {
		r.t.Fatal(err)
	}
	pg.UseTodoState(statestore.Machine{})
	r.t.Cleanup(pg.Close)
	return pg
}

func (r *rig) seed(key string, value any) {
	r.t.Helper()
	if err := r.pg.PutSetting(r.t.Context(), key, value); err != nil {
		r.t.Fatal(err)
	}
}

// fence is the end of a manager's hold on its writer lease.
type fence struct {
	ctx context.Context
	end context.CancelCauseFunc
}

func (f *fence) Context() context.Context { return f.ctx }

// start is a new manager on what the database holds.
func (r *rig) start() *process { return r.startWith(nil) }

// lead is a new manager that takes the writer lease over from the one before it, which learns so at once.
func (r *rig) lead(holder string) *process {
	r.t.Helper()
	old := r.p
	p := r.startWith(func(pg *db.DB) {
		lease, err := pg.TakeoverManagerWriterLease(r.t.Context(), holder, time.Minute)
		if err != nil {
			r.t.Fatal(err)
		}
		pg.SetWriterLease(lease)
	})
	if old != nil && old.fence != nil {
		old.fence.end(db.ErrWriterLeaseLost)
	}
	return p
}

func (r *rig) startWith(lease func(*db.DB)) *process {
	r.t.Helper()
	p := &process{t: r.t, node: r.node, pg: r.open()}
	p.Store = repositorystore.New(p.pg)
	opts := assistant.Options{Hub: p, Store: func() assistant.Store { return p }, Modules: []modapi.Module{}, RelayNow: r.clock.Now}
	if lease != nil {
		lease(p.pg)
		ctx, end := context.WithCancelCause(context.Background())
		p.fence = &fence{ctx, end}
		opts.WriterLeaseFence = p.fence
	}
	var ended atomic.Bool
	opts.Logf = func(format string, args ...any) {
		if !ended.Load() && !p.dead.Load() && (os.Getenv("DRILL_LOG") != "" || strings.Contains(format, "relay") || strings.Contains(format, "approval") || strings.Contains(format, "undelivered")) {
			r.t.Logf(format, args...)
		}
	}
	if r.fleet {
		opts.Devices = &fleet{Devices: devices.New(devices.Options{}), p: p}
	}
	if r.hook != nil {
		p.onSave(r.hook)
		r.hook = nil
	}
	p.svc = assistant.New(opts)
	r.t.Cleanup(func() { ended.Store(true); p.kill(); p.svc.Close() })
	r.p = p
	return p
}

// run starts what the manager does on its own, startup recovery included.
func (p *process) run() {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.svc.Run(ctx) }()
	p.t.Cleanup(func() { p.kill(); stop(); <-done })
}

func (r *rig) waitFor(what string, cond func() bool) {
	r.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) { // sleep-ok: a test poll interval
		if cond() {
			return
		}
	}
	r.t.Fatalf("timed out waiting for %s", what)
}

// quiet waits until the manager has made no call for a while.
func (r *rig) quiet() {
	for last, same := int64(-1), 0; same < 15; time.Sleep(10 * time.Millisecond) { // sleep-ok: a test poll interval
		now := r.p.calls.Load()
		if same++; now != last {
			last, same = now, 0
		}
	}
}

// pass is d going by, and the node reporting its conversations.
func (r *rig) pass(d time.Duration) {
	r.clock.Advance(d)
	r.p.svc.SessionsChanged(r.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.node.list()})
	r.quiet()
}

// recover lets the manager work until nothing waits for conversation id, for at most limit.
func (r *rig) recover(id string, limit time.Duration) (took time.Duration) {
	r.pass(0)
	for len(r.queued(id)) > 0 && took < limit {
		r.pass(11 * time.Second)
		took += 11 * time.Second
	}
	return took
}

// queued is what the database has waiting for conversation id, in either stored layout.
func (r *rig) queued(id string) []map[string]any {
	r.t.Helper()
	var doc struct {
		Queue map[string][]map[string]any `json:"queue"`
	}
	var row struct {
		Queue []map[string]any `json:"queue"`
	}
	if _, err := r.pg.Setting(context.Background(), relayKey, &doc); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.Setting(context.Background(), rowPrefix+id, &row); err != nil {
		r.t.Fatal(err)
	}
	return append(doc.Queue[id], row.Queue...)
}

// layouts runs test on both stored shapes of the queue: one document (the default), and a row per conversation.
func layouts(t *testing.T, test func(t *testing.T)) {
	for _, l := range []struct{ name, rows string }{{"document", ""}, {"rows", "1"}} {
		t.Run(l.name, func(t *testing.T) {
			t.Setenv("PERSONA_RELAY_ROW_WRITES", l.rows)
			test(t)
		})
	}
}

func isRelay(key string) bool { return key == relayKey || strings.HasPrefix(key, rowPrefix) }
