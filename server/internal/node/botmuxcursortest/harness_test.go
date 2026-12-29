package botmuxcursortest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	topicA = "11111111-1111-4111-8111-111111111111" // sessions of botmux
	topicB = "22222222-2222-4222-8222-222222222222"
	convA  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" // conversations of Cursor
	convB  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	rowA   = cursor.IDPrefix + convA
	rowB   = cursor.IDPrefix + convB
	cwd    = "/work/app"
)

// fakeBotmux is the botmux of the computer: the sessions it runs, and what was sent to them. It takes messages only.
type fakeBotmux struct {
	mu      sync.Mutex
	agents  []host.Agent
	sent    []string // "<session>: <text>"
	refusal string   // Prompt is refused with this code, nothing delivered
}

var errRefused = errors.New("refused")

// installed is the botmux of the test that runs. A build's modules are provided once, so the tests share one.
var installed atomic.Pointer[fakeBotmux]

type service struct{}

func init() { engineport.ProvideBotmux("engines-extra", service{}) }

func (service) OpenHost(string, func(string, ...any)) engineport.BotmuxHost { return installed.Load() }
func (service) FindBin() string                                             { return "/opt/botmux" }
func (service) OwnerCandidates() (c proto.BotmuxOwnerCandidates)            { return c }
func (service) DaemonDown(error) (app, why string, ok bool)                 { return "", "", false }
func (service) OwnerRefusalKind(err error) (string, bool) {
	b := installed.Load()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refusal, errors.Is(err, errRefused)
}

func (b *fakeBotmux) Kind() string                                                 { return host.Botmux }
func (b *fakeBotmux) Version(context.Context) string                               { return "1.0.0" }
func (b *fakeBotmux) PaneEnv() string                                              { return "BOTMUX_SESSION_ID" }
func (b *fakeBotmux) CanDriveScreen() bool                                         { return false }
func (b *fakeBotmux) CanTypeText() bool                                            { return false }
func (b *fakeBotmux) SetOwner(proto.BotmuxOwnerUnionID)                            {}
func (b *fakeBotmux) RefreshCapsAsync(string)                                      {}
func (b *fakeBotmux) ExternalTriggerNotice() (r proto.BotmuxExternalTriggerReason) { return r }
func (b *fakeBotmux) CachedSessionTurns(string) []transcript.BotmuxTurn            { return nil }
func (b *fakeBotmux) SessionTurns(context.Context, string) ([]transcript.BotmuxTurn, bool) {
	return nil, false
}
func (b *fakeBotmux) RefreshSessionTurnsAsync(context.Context, string, func([]transcript.BotmuxTurn)) {
}

func (b *fakeBotmux) Agents(context.Context) ([]host.Agent, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.agents), nil
}

func (b *fakeBotmux) Snapshot(ctx context.Context) (*host.Layout, error) {
	agents, err := b.Agents(ctx)
	return &host.Layout{Agents: agents, Panes: slices.Clone(agents)}, err
}

func (b *fakeBotmux) Agent(ctx context.Context, pane host.PaneRef) (*host.Agent, error) {
	agents, _ := b.Agents(ctx)
	for _, a := range agents {
		if host.ParsePane(a.PaneID).ID == pane.ID {
			return &a, nil
		}
	}
	return nil, host.ErrNoAgent
}

func (b *fakeBotmux) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return "", host.ErrUnsupported
}
func (b *fakeBotmux) SendText(context.Context, host.PaneRef, string) error {
	return host.ErrUnsupported
}
func (b *fakeBotmux) SendKeys(context.Context, host.PaneRef, ...string) error {
	return host.ErrUnsupported
}
func (b *fakeBotmux) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	return nil, nil
}

func (b *fakeBotmux) Prompt(_ context.Context, pane host.PaneRef, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refusal != "" {
		return host.Mark(errRefused, host.ErrNotDelivered)
	}
	b.sent = append(b.sent, pane.ID+": "+text)
	return nil
}

// runs makes these the sessions botmux has from now on.
func (b *fakeBotmux) runs(agents ...host.Agent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.agents = agents
}

// got is what was sent to the sessions, forgotten once read.
func (b *fakeBotmux) got() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	sent := b.sent
	b.sent = nil
	return sent
}

// session is a Cursor session as botmux reports it: conv is the conversation it says it runs ("" none yet).
func session(id, conv, status string) host.Agent {
	a := host.Agent{Agent: "cursor", AgentStatus: status, Cwd: cwd, PaneID: host.PaneRef{Kind: host.Botmux, ID: id}.String()}
	if conv != "" {
		a.AgentSession = &host.AgentSession{Kind: "id", Value: conv}
	}
	return a
}

// line is a line of a Cursor transcript. A user's is what botmux wrote, in Cursor's envelope.
func line(role, text string) string {
	if role == "user" {
		text = "<timestamp>Monday, Dec 28, 2026, 10:00 AM (UTC)</timestamp>\n<user_query>\n" + text + "\n</user_query>"
	}
	b, _ := json.Marshal(map[string]any{"role": role, "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}})
	return string(b)
}

// oneNode is a node with a botmux, in a home of its own, and the hub's side of its connection.
type oneNode struct {
	t      *testing.T
	home   string
	hub    *rpc.Peer
	botmux *fakeBotmux
	mu     sync.Mutex
	pushed []push // of the watched session
}

// push is what a watcher is told: items, or that the history is another one now, to be read again.
type push struct {
	Items   []proto.Item `json:"items"`
	History string       `json:"history"`
	FromSeq *int         `json:"from_seq"`
	ToSeq   int          `json:"to_seq"`
}

// start runs a node whose botmux has these sessions. states are the hub's records of sessions.
func start(t *testing.T, states map[string]any, agents ...host.Agent) *oneNode {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the node here listens on unix sockets")
	}
	home, err := os.MkdirTemp("", "bmc") // a socket's path must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	testhome.ClearPersonaHome(t) // else the node writes its hooks to the home of whoever runs the test
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
	data := filepath.Join(home, ".persona")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	o := &oneNode{t: t, home: home, botmux: &fakeBotmux{agents: agents}}
	installed.Store(o.botmux)
	n, err := node.New("test")
	if err != nil {
		t.Fatal(err)
	}
	nodeEnd, hubEnd := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	var done sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		_, _ = hubEnd.Close(), nodeEnd.Close()
		done.Wait()
	})
	done.Go(func() {
		_ = node.ServeStandalone(ctx, n, node.LocalConfig{DataDir: data, AttachPath: filepath.Join(data, "attach.sock"),
			HookPath: filepath.Join(data, "hook.sock"), RuntimePath: filepath.Join(data, "runtime.sock")}, nodeEnd, nodeEnd)
	})
	o.hub = rpc.New("hub", hubEnd)
	o.hub.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": states}, nil
		}
		return map[string]any{}, nil
	}
	o.hub.OnEvent = func(method string, params json.RawMessage) {
		var p push
		if method == "session.items" && json.Unmarshal(params, &p) == nil {
			o.mu.Lock()
			defer o.mu.Unlock()
			o.pushed = append(o.pushed, p)
		}
	}
	done.Go(func() { _ = o.hub.Serve(ctx, hubEnd) })
	o.must("node.configure", map[string]any{"engine": "none", "machine_id": "box", "botmux": true,
		"codex": map[string]any{"homes": []string{codexHome}, "legacy_home": codexHome, "discovery": false}}, nil)
	return o
}

// write puts a conversation where Cursor keeps it and returns its transcript.
func (o *oneNode) write(conv string, lines ...string) string {
	o.t.Helper()
	chat := filepath.Join(cursor.WorkspaceDir(filepath.Join(o.home, ".cursor"), cwd), conv)
	dir := filepath.Join(o.home, ".cursor", "projects", "work-app", "agent-transcripts", conv)
	meta, _ := json.Marshal(map[string]any{"schemaVersion": 1, "createdAtMs": time.Now().UnixMilli(), "hasConversation": true, "title": "topic", "cwd": cwd})
	path := filepath.Join(dir, conv+".jsonl")
	for _, err := range []error{os.MkdirAll(chat, 0o700), os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(chat, "store.db"), nil, 0o600),
		os.WriteFile(filepath.Join(chat, "meta.json"), meta, 0o600), os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)} {
		if err != nil {
			o.t.Fatal(err)
		}
	}
	return path
}

// add appends a line to a transcript.
func (o *oneNode) add(path, line string) {
	o.t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		o.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(line + "\n"); err != nil {
		o.t.Fatal(err)
	}
}

// until looks every few milliseconds whether what is there.
func (o *oneNode) until(what string, there func() bool) {
	o.t.Helper()
	tick, late := time.NewTicker(20*time.Millisecond), time.After(20*time.Second)
	defer tick.Stop()
	for !there() {
		select {
		case <-tick.C:
		case <-late:
			o.t.Fatalf("no %s", what)
		}
	}
}

// watched is what the watcher was told so far: the items, and the last history.
func (o *oneNode) watched() (items []proto.Item, history string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, p := range o.pushed {
		items, history = append(items, p.Items...), p.History
	}
	return items, history
}

func (o *oneNode) call(method string, params map[string]any, res any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return o.hub.Call(ctx, method, params, res)
}

func (o *oneNode) must(method string, params map[string]any, res any) {
	o.t.Helper()
	if err := o.call(method, params, res); err != nil {
		o.t.Fatalf("%s: %v", method, err)
	}
}

// rows are the sessions the node lists.
func (o *oneNode) rows() map[string]proto.Session {
	o.t.Helper()
	var res struct {
		Sessions []proto.Session `json:"sessions"`
	}
	o.must("sessions.list", map[string]any{}, &res)
	rows := map[string]proto.Session{}
	for _, s := range res.Sessions {
		if _, twice := rows[s.SessionID]; twice {
			o.t.Fatalf("%s is listed twice", s.SessionID)
		}
		rows[s.SessionID] = s
	}
	return rows
}

func (o *oneNode) send(id, text string, more map[string]any) error {
	params := map[string]any{"session_id": id, "text": text}
	for k, v := range more {
		params[k] = v
	}
	return o.call("session.send", params, nil)
}
