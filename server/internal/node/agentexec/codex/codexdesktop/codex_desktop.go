package codexdesktop

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Codex desktop App keeps a local message bus — <CODEX_HOME>/ipc/ipc.sock, on Windows the named pipe
// \\.\pipe\codex-ipc (codex_desktop_unix.go, codex_desktop_windows.go): its windows ask each other to run a turn in a
// thread one of them owns. Persona joins that bus as one more client, so a message from the phone runs in the App
// window that owns the thread — it shows in the App, and no second writer opens the rollout.
//
// Frames are a 4-byte little-endian length and a JSON object. Every request carries the version the App expects for
// its method; without it no client claims the request and the bus answers "no-client-found".

const codexDesktopTimeout = 60 * time.Second

const (
	codexDesktopUnavailableKey = "codex-desktop.control_unavailable"
	codexDesktopQueuePausedKey = "codex-desktop.queue_paused_after_interrupt"
)

var errCodexDesktopQueuePaused = errors.New("codex desktop queue paused after interrupt")

// This refusal is safe to retry: no turn or settings request reached the App. Keep transport diagnostics out of
// the user-facing message, including the stale socket's path after an App update removes the bus.
func CodexDesktopUnavailable(ctx context.Context) error {
	return refusal("codex_read_only", i18n.T(i18n.From(ctx), codexDesktopUnavailableKey), nil)
}

func codexDesktopQueuePausedError(ctx context.Context) error {
	return refusal("codex_read_only", i18n.T(i18n.From(ctx), codexDesktopQueuePausedKey), nil)
}

// CodexDesktopLoadWait: how long a thread the App has not loaded (one a thread just created, one not opened since the
// App started) is given to load after the App is asked to open it.
var CodexDesktopLoadWait = 30 * time.Second

var codexDesktopVersions = map[string]int{
	"thread-owner-discovery":                 1,
	"thread-follower-start-turn":             2,
	"thread-follower-interrupt-turn":         4,
	"thread-follower-update-thread-settings": 2, // codex_desktop_effort.go
	"thread-follower-read-model-settings":    1,
}

var errCodexDesktopNotLoaded = errors.New("Codex App 没能打开这个对话：在电脑的 Codex App 里打开它一次再发")

type codexDesktopFrame struct {
	Type            string          `json:"type"`
	RequestID       string          `json:"requestId,omitempty"`
	Method          string          `json:"method,omitempty"`
	ResultType      string          `json:"resultType,omitempty"`
	Error           string          `json:"error,omitempty"`
	HandledByClient string          `json:"handledByClientId,omitempty"`
	Result          json.RawMessage `json:"result,omitempty"`
	Params          any             `json:"params,omitempty"`
	Version         int             `json:"version,omitempty"`
	TargetClientID  string          `json:"targetClientId,omitempty"`
	Response        any             `json:"response,omitempty"`
}

type codexDesktop struct{ conn net.Conn }

// Wire params for the desktop IPC methods. JSON tags and omission behavior
// mirror the node payloads exactly.

type codexInitializeParams struct {
	ClientType string `json:"clientType"`
}

type codexDiscoveryResponse struct {
	CanHandle bool `json:"canHandle"`
}

type codexOwnerDiscoveryParams struct {
	HostID         string `json:"hostId"`
	ConversationID string `json:"conversationId"`
}

type codexStopParams struct {
	ConversationID string `json:"conversationId"`
	Mode           string `json:"mode"`
}

type codexTurnStartRequest struct {
	ThreadID            string      `json:"threadId"`
	ClientUserMessageID string      `json:"clientUserMessageId"`
	Input               []TurnInput `json:"input"`
}

type codexTurnStartParams struct {
	ConversationID string `json:"conversationId"`
	TurnStart      struct {
		Request codexTurnStartRequest `json:"request"`
		Context struct{}              `json:"context"`
	} `json:"turnStart"`
}

func dialCodexDesktop(ctx context.Context, home string) (*codexDesktop, error) {
	conn, err := dialCodexDesktopBus(ctx, home)
	if err != nil {
		return nil, err
	}
	return joinCodexDesktopBus(ctx, conn)
}

// joinCodexDesktopBus introduces Persona on conn, which it closes when the bus does not answer.
func joinCodexDesktopBus(ctx context.Context, conn net.Conn) (*codexDesktop, error) {
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c := &codexDesktop{conn: conn}
	if _, err := c.request("initialize", codexInitializeParams{ClientType: codexAssistantClient}, ""); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *codexDesktop) close() { c.conn.Close() }

func (c *codexDesktop) write(f codexDesktopFrame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_, err = c.conn.Write(EncodeFrame(b))
	return err
}

func (c *codexDesktop) read() (codexDesktopFrame, error) {
	var f codexDesktopFrame
	payload, err := ReadFramePayload(c.conn)
	if err != nil {
		return f, err
	}
	return f, json.Unmarshal(payload, &f)
}

// request sends one request and waits for its response; broadcasts are skipped, and the bus asking whether Persona
// handles someone else's request is told no at once (it would otherwise wait out its timeout for every request).
func (c *codexDesktop) request(method string, params any, target string) (codexDesktopFrame, error) {
	id := newUUID()
	if err := c.write(codexDesktopFrame{Type: "request", RequestID: id, Method: method, Params: params, Version: codexDesktopVersions[method], TargetClientID: target}); err != nil {
		return codexDesktopFrame{}, err
	}
	for {
		f, err := c.read()
		if err != nil {
			return f, err
		}
		switch f.Type {
		case "client-discovery-request":
			if err := c.write(codexDesktopFrame{Type: "client-discovery-response", RequestID: f.RequestID, Response: codexDiscoveryResponse{CanHandle: false}}); err != nil {
				return f, err
			}
		case "response":
			if f.RequestID != id {
				continue
			}
			if f.ResultType != "success" {
				return f, fmt.Errorf("codex app ipc %s: %s", method, f.Error)
			}
			return f, nil
		}
	}
}

// StartCodexDesktopTurn asks the window owning src's thread to run a turn with input, as the App's own composer does.
func (n *Driver) StartCodexDesktopTurn(ctx context.Context, src Source, input []TurnInput) error {
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	c, err := dialCodexDesktop(ctx, src.home)
	if err != nil {
		// The App may have restarted between the routing decision and delivery of a held message.
		if missingCodexDesktopBus(err) {
			if cli := CodexDesktopQueueCLI(src.home); cli != "" {
				return n.EnqueueCodexDesktop(ctx, cli, src, input)
			}
		}
		return CodexDesktopUnavailable(ctx)
	}
	defer c.close()
	owner, err := c.loadedOwner(ctx, src.thread)
	if err != nil {
		return err
	}
	clientID := sessionexec.SendTrace(ctx)
	if clientID == "" {
		clientID = newUUID()
	}
	turn := codexTurnStartParams{ConversationID: src.thread}
	turn.TurnStart.Request = codexTurnStartRequest{
		ThreadID:            src.thread,
		ClientUserMessageID: clientID,
		Input:               input,
	}
	if _, err := c.request("thread-follower-start-turn", turn, owner.HandledByClient); err != nil {
		// The owner took the request: whether the turn started is not known.
		return uncertain(err)
	}
	n.chats.Changed()
	return nil
}

// InterruptCodexDesktop stops the turn running in a thread the Codex App owns, as the App's own stop button does
// (thread-follower-interrupt-turn, mode "user-stop": the turn and the subagents it started). A thread no App window has
// loaded runs no turn there, and it is not opened to be stopped.
func (n *Driver) InterruptCodexDesktop(ctx context.Context, src Source) error {
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	c, err := dialCodexDesktop(ctx, src.home)
	if err != nil {
		return CodexDesktopUnavailable(ctx)
	}
	defer c.close()
	owner, err := c.owner(src.thread)
	if err != nil {
		return refusal("codex_read_only", "没有可停止的已观察轮次", nil)
	}
	stop := codexStopParams{ConversationID: src.thread, Mode: "user-stop"}
	if _, err := c.request("thread-follower-interrupt-turn", stop, owner.HandledByClient); err != nil {
		return err
	}
	n.chats.Changed()
	return nil
}

// chatTurn interrupts the turn of one chat of the App.
type chatTurn struct {
	driver *Driver
	chat   Source
}

func (t chatTurn) Interrupt(ctx context.Context, _ agentexec.Binding, _ agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	if err := t.driver.InterruptCodexDesktop(ctx, t.chat); err != nil {
		return 0, err
	}
	return agentexec.InterruptRequested, nil
}

// Origin is where a rollout's thread came from, from its first line (session_meta): the Codex App writes
// originator "Codex Desktop" or "codex_work_desktop" (source "vscode" for its chats, "exec" for its background runs, a thread_spawn object for
// subagents), the Codex CLI "codex-tui" / "cli", `codex exec` and the SDKs over it "codex_exec" / "codex_sdk_*" with
// source "exec" (their subagents keep the originator). Only the App's threads go through its IPC bus.
type Origin struct {
	desktop  bool
	userChat bool // a desktop UI thread explicitly classified as user-created
	// persona: a chat Persona started in the App (originator codexAppClient, codexapp_new.go), which the App lists
	// without a record in its state; desktop too, so its subagents are the App's as well.
	persona bool
	cli     bool
	// exec: a one-shot run a program started (`codex exec`, an SDK, the App's background runs) or a subagent of one:
	// nobody's conversation, not listed in Agents (programRun).
	exec         bool
	sub          bool
	agentCreated bool // thread_source == "agent_created_thread" (#19545)
	// guardian: an approval review, a subagent of source {"subagent": {"other": "guardian"}} that Codex runs on a tool
	// call before the call runs. Its rollout holds only the review's request and assessment: not listed (#5486).
	guardian   bool
	originator string // session_meta.payload.originator
	source     string // string form of session_meta.payload.source ("" when an object)
	root       string // session_id identifies the shared root on newer Codex versions
	parent     string // the thread that spawned this subagent
	// started holds when the thread began, the session_meta line's time (Session.StartedAt), made once for every row
	// of the thread: a hierarchy is never written once set, so the rows share it. Nil when the line has no time.
	started *proto.SessionHierarchy
}

const codexOriginsMax = 32768

type codexOriginEntry struct {
	origin Origin
	valid  bool // true once session_meta parsed; the first line never changes
	size   int64
	mtime  time.Time
}

var codexOrigins = struct {
	sync.Mutex
	m *lru[string, codexOriginEntry]
}{m: newLRU[string, codexOriginEntry](codexOriginsMax)}

// CodexOriginOpen is how ReadOrigin opens a rollout (tests wrap it to count opens).
var CodexOriginOpen = os.Open

// ReadOrigin is where the rollout at path came from, by its first line; the zero Origin while that says nothing. stat is
// how path is looked at.
func ReadOrigin(path string, stat func(string) (os.FileInfo, error)) Origin {
	if path == "" {
		return Origin{}
	}
	codexOrigins.Lock()
	entry, ok := codexOrigins.m.get(path)
	codexOrigins.Unlock()
	if ok && entry.valid {
		return entry.origin
	}
	var st os.FileInfo
	if ok {
		var err error
		st, err = stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				codexOrigins.Lock()
				if cur, exists := codexOrigins.m.peek(path); exists && !cur.valid {
					codexOrigins.m.delete(path)
				}
				codexOrigins.Unlock()
			}
			return Origin{}
		}
		if st.Size() == entry.size && st.ModTime().Equal(entry.mtime) {
			return Origin{}
		}
	}
	f, err := CodexOriginOpen(path)
	if err != nil {
		return Origin{}
	}
	defer f.Close()
	// Stat before reading so a write that lands after a partial/empty read cannot be negative-cached.
	if info, statErr := f.Stat(); statErr == nil {
		st = info
	}
	storeNegative := func() Origin {
		if st != nil {
			codexOrigins.Lock()
			if cur, exists := codexOrigins.m.peek(path); !exists || !cur.valid {
				codexOrigins.m.put(path, codexOriginEntry{size: st.Size(), mtime: st.ModTime()})
			}
			codexOrigins.Unlock()
		}
		return Origin{}
	}
	o, ok := readOriginLine(f)
	if !ok {
		return storeNegative()
	}
	codexOrigins.Lock()
	codexOrigins.m.put(path, codexOriginEntry{origin: o, valid: true})
	codexOrigins.Unlock()
	return o
}

// ReadOriginNow is ReadOrigin past the cache: what the rollout at path says at this moment.
func ReadOriginNow(path string) Origin {
	f, err := CodexOriginOpen(path)
	if err != nil {
		return Origin{}
	}
	defer f.Close()
	o, _ := readOriginLine(f)
	return o
}

func readOriginLine(f *os.File) (Origin, bool) {
	reader, closeReader, err := CodexRolloutReader(f)
	if err != nil {
		return Origin{}, false
	}
	defer closeReader()
	br := codexLineReaders.Get().(*bufio.Reader)
	br.Reset(io.LimitReader(reader, codexHeaderLineMax))
	line, readErr := br.ReadBytes('\n')
	br.Reset(nil)
	codexLineReaders.Put(br)
	if readErr != nil && len(line) == 0 {
		return Origin{}, false
	}
	return ParseOriginHeader(line, codexAppClient, ParseCodexSourceObject)
}

// OfApp is whether the thread is a chat of the App: not a run a program started, a subagent or a review.
func (o Origin) OfApp() bool {
	return o.desktop && !o.exec && !o.sub && o.parent == "" && !o.guardian
}

// Interactive is whether the thread is one a person talks to: not a run a program started, a subagent, a review or a
// record that does not say.
func (o Origin) Interactive() bool {
	if o.exec || o.sub || o.guardian || o.parent != "" {
		return false
	}
	return o.cli || o.desktop || o.originator != "" || o.source == "cli" || o.source == "vscode"
}

// SharedStamp: a shared app-server can stamp the node's initialize name on an App-created chat (#10438).
func (o Origin) SharedStamp() bool {
	return o.originator == codexAssistantClient && o.source == "vscode" && !o.sub
}

// loadedOwner is the App window that owns the thread, the App asked to open it when none does: it loads a thread it is
// asked to open (codex://threads/<id>, in front — opened in the background it does not), then its window owns it. An
// opener that cannot ask (no codex:// handler) skips the wait. Refused (codex_desktop_not_loaded) when no window does.
func (c *codexDesktop) loadedOwner(ctx context.Context, thread string) (codexDesktopFrame, error) {
	owner, err := c.owner(thread)
	if err != nil && OpenCodexThread(thread) == nil {
		deadline := time.Now().Add(CodexDesktopLoadWait)
		for err != nil && time.Now().Before(deadline) && ctx.Err() == nil {
			time.Sleep(time.Second)
			owner, err = c.owner(thread)
		}
	}
	if err != nil {
		return owner, refusal("codex_desktop_not_loaded", errCodexDesktopNotLoaded.Error(), nil)
	}
	return owner, nil
}

// owner: the App window that owns the thread.
func (c *codexDesktop) owner(thread string) (codexDesktopFrame, error) {
	f, err := c.request("thread-owner-discovery", codexOwnerDiscoveryParams{HostID: "local", ConversationID: thread}, "")
	if err == nil && f.HandledByClient == "" {
		err = errCodexDesktopNotLoaded
	}
	return f, err
}

// maxFrameBytes caps one Codex desktop bus frame payload.
const maxFrameBytes uint32 = 64 << 20

// EncodeFrame prefixes payload with the bus's 4-byte little-endian length.
func EncodeFrame(payload []byte) []byte {
	buf := make([]byte, 4+len(payload))
	binary.LittleEndian.PutUint32(buf[:4], uint32(len(payload)))
	copy(buf[4:], payload)
	return buf
}

// ReadFramePayload reads one length-prefixed frame payload. A zero or
// oversize length is rejected without allocating the body.
func ReadFramePayload(r io.Reader) ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(head[:])
	if n == 0 || n > maxFrameBytes {
		return nil, fmt.Errorf("codex app ipc: bad frame length %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}

// ChatFacts are the already-resolved facts the desktop-chat eligibility
// decision needs. The node package reads the rollout origin, sidebar state and
// active state-DB row; this package only applies the classification. Fields
// are unexported; NewChatFacts constructs the bundle.
type ChatFacts struct {
	pathGone bool // the rollout path no longer exists

	goneFound bool // a state-DB thread row exists for the gone path
	goneSub   bool // that row's origin is a subagent

	exec      bool
	sub       bool
	parentSet bool

	persona      bool
	userChat     bool
	desktop      bool
	sharedStamp  bool // shared app-server stamped with the assistant client
	originVSCode bool // the rollout origin source is the string "vscode"

	listed bool // the sidebar lists the thread

	dbFound      bool // an active state-DB row corroborates the thread
	dbSub        bool
	dbExec       bool
	dbSource     string
	dbOriginator string
}

// NewChatFacts builds the classification facts.
func NewChatFacts(
	pathGone, goneFound, goneSub bool,
	exec, sub, parentSet bool,
	persona, userChat, desktop, sharedStamp, originVSCode, listed bool,
	dbFound, dbSub, dbExec bool, dbSource, dbOriginator string,
) ChatFacts {
	return ChatFacts{
		pathGone: pathGone, goneFound: goneFound, goneSub: goneSub,
		exec: exec, sub: sub, parentSet: parentSet,
		persona: persona, userChat: userChat, desktop: desktop, sharedStamp: sharedStamp, originVSCode: originVSCode, listed: listed,
		dbFound: dbFound, dbSub: dbSub, dbExec: dbExec, dbSource: dbSource, dbOriginator: dbOriginator,
	}
}

// Eligible reports whether a source is a user-facing Codex App chat rather
// than an exec/SDK run, subagent, guardian review or unattributed record.
func (f ChatFacts) Eligible() bool {
	if f.pathGone {
		// Its rollout is gone: only a sidebar-listed database thread, not a subagent.
		return f.goneFound && !f.goneSub
	}
	if f.exec || f.sub || f.parentSet {
		return false
	}
	if f.persona || f.userChat {
		return true
	}
	if (f.desktop || f.sharedStamp) && f.listed {
		return true
	}
	// An unarchived Desktop thread in state_<n>.sqlite (paginated, projectless)
	// can still have its rollout on disk without thread_source and without an
	// assignment. Corroborate it with the active state-DB row.
	if f.desktop && f.originVSCode {
		return f.dbFound && !f.dbSub && !f.dbExec && strings.TrimSpace(f.dbSource) == "vscode" &&
			(f.dbOriginator == "" || f.dbOriginator == "Codex Desktop" || f.dbOriginator == "codex_work_desktop")
	}
	return false
}

// Accessors for the classified facts.

func (o Origin) Desktop() bool      { return o.desktop }
func (o Origin) Persona() bool      { return o.persona }
func (o Origin) CLI() bool          { return o.cli }
func (o Origin) Exec() bool         { return o.exec }
func (o Origin) Sub() bool          { return o.sub }
func (o Origin) UserChat() bool     { return o.userChat }
func (o Origin) AgentCreated() bool { return o.agentCreated }
func (o Origin) Guardian() bool     { return o.guardian }
func (o Origin) Originator() string { return o.originator }
func (o Origin) Source() string     { return o.source }
func (o Origin) Parent() string     { return o.parent }
func (o Origin) Root() string       { return o.root }
func (o Origin) Started() *proto.SessionHierarchy {
	return o.started
}

// SourceObjectParser reads a thread source that is a JSON object: the spawned
// parent (thread_spawn.parent_thread_id) and whether it is a guardian review or
// a subagent. The node injects nodekit's parser.
type SourceObjectParser func(raw json.RawMessage) (parent string, guardian, sub bool)

// ParseOriginHeader decodes and classifies the first session_meta line of a
// rollout. appClient is the originator name Persona starts desktop chats with.
// It returns ok=false when the line is not a session_meta record; the caller
// applies its negative-cache policy.
func ParseOriginHeader(line []byte, appClient string, parseSource SourceObjectParser) (Origin, bool) {
	var m struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			Originator   string          `json:"originator"`
			Parent       string          `json:"parent_thread_id"`
			SessionID    string          `json:"session_id"`
			ThreadSource string          `json:"thread_source"`
			Source       json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "session_meta" {
		return Origin{}, false
	}
	o := Origin{
		desktop:    m.Payload.Originator == "Codex Desktop" || m.Payload.Originator == "codex_work_desktop" || m.Payload.Originator == appClient,
		persona:    m.Payload.Originator == appClient,
		cli:        m.Payload.Originator == "codex-tui" || m.Payload.Originator == "codex_cli_rs",
		originator: m.Payload.Originator,
	}
	if at, err := time.Parse(time.RFC3339Nano, m.Timestamp); err == nil && !at.IsZero() {
		o.started = &proto.SessionHierarchy{StartedAt: at.UTC()}
	}
	var source string
	if json.Unmarshal(m.Payload.Source, &source) != nil {
		source = "" // an object: a subagent
	}
	o.source = source
	o.exec = source == "exec" || m.Payload.Originator == "codex_exec" || strings.HasPrefix(m.Payload.Originator, "codex_sdk")
	o.userChat = o.desktop && source == "vscode" && m.Payload.ThreadSource == "user"
	o.agentCreated = m.Payload.ThreadSource == "agent_created_thread"
	var spawned string
	if parseSource != nil {
		spawned, o.guardian, o.sub = parseSource(m.Payload.Source)
	}
	o.parent = firstNonEmpty(m.Payload.Parent, spawned)
	o.sub = o.sub || o.parent != "" || source == "subagent" || m.Payload.ThreadSource == "subagent"
	if o.sub {
		o.root = m.Payload.SessionID
	}
	if o.sub || o.agentCreated || o.exec {
		if o.started != nil {
			o.started.AgentIntroduced = true
		} else {
			o.started = &proto.SessionHierarchy{AgentIntroduced: true}
		}
	}
	return o, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// ParseCodexSourceObject parses a Codex session_meta / state DB subagent source
// object, returning the parent thread id and guardian/subagent flags.
func ParseCodexSourceObject(raw json.RawMessage) (parent string, guardian, sub bool) {
	var top struct {
		Subagent json.RawMessage `json:"subagent"`
	}
	if json.Unmarshal(raw, &top) != nil || len(top.Subagent) == 0 || string(top.Subagent) == "null" {
		return "", false, false
	}
	var spawn struct {
		ThreadSpawn struct {
			Parent string `json:"parent_thread_id"`
		} `json:"thread_spawn"`
		Other string `json:"other"`
	}
	if top.Subagent[0] == '{' && json.Unmarshal(top.Subagent, &spawn) == nil {
		parent, guardian = spawn.ThreadSpawn.Parent, spawn.Other == "guardian"
	}
	return parent, guardian, true
}

// AppThreadOriginParts classifies a row from its raw thread_source, source and
// originator columns.
func AppThreadOriginParts(threadSource, source, originator string) Origin {
	ts := strings.TrimSpace(threadSource)
	src := strings.TrimSpace(source)
	o := Origin{
		desktop:      true,
		agentCreated: ts == "agent_created_thread",
		exec:         src == "exec" || originator == "codex_exec" || strings.HasPrefix(originator, "codex_sdk"),
		sub:          ts == "subagent",
	}
	if !strings.HasPrefix(src, "{") {
		o.sub = o.sub || src == "subagent"
		return o
	}
	var sub bool
	o.parent, o.guardian, sub = ParseCodexSourceObject(json.RawMessage(src))
	o.sub = o.sub || sub
	return o
}

// The model and effort a chat of the Codex App runs its next turn with, changed from the phone (#5575) as with the
// App's own picker: the window that owns the chat is asked over the App's bus (codex_desktop.go) to update the thread's
// settings for its next turn (thread-follower-update-thread-settings), so a running turn goes on as it was, and the
// App's picker shows the new model and effort too. The change counts once the window's read-model-settings shows it.
//
// The levels offered are what the chat's model takes on the App's own codex (model/list), as for a thread on an
// app-server (codex_effort.go); the phone's choice is shown until a turn starts after it, whose record then tells.

// codexThreadSettings is the threadSettings object of
// thread-follower-update-thread-settings. Empty fields are omitted exactly as
// the conditional map writes were.
type codexThreadSettings struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

type codexUpdateSettingsParams struct {
	ConversationID string              `json:"conversationId"`
	ThreadSettings codexThreadSettings `json:"threadSettings"`
}

type codexConversationParams struct {
	ConversationID string `json:"conversationId"`
}

// SetSettings sets the model and effort ("" leaves one as it is) of the next turn of src in the App window that owns it,
// which the App is asked to open first, as for a message. It is set once the window reads it back; the turn running, if
// any, goes on with its own. read is the effort the window then has, "" when it says none.
func (n *Driver) SetSettings(ctx context.Context, src Source, model, effort string) (read string, _ error) {
	what := "思考强度"
	if model != "" {
		what = "模型"
	}
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	c, err := dialCodexDesktop(ctx, src.home)
	if err != nil {
		return "", CodexDesktopUnavailable(ctx)
	}
	defer c.close()
	owner, err := c.loadedOwner(ctx, src.thread)
	if err != nil {
		return "", err
	}
	f, err := c.request("thread-follower-update-thread-settings", codexUpdateSettingsParams{ConversationID: src.thread, ThreadSettings: codexThreadSettings{Model: model, Effort: effort}}, owner.HandledByClient)
	if err != nil {
		if f.Type == "response" { // the window answered: it did not take it
			return "", refusal("codex_refused", what+"没有改成：Codex App 回复「"+f.Error+"」", nil)
		}
		return "", fmt.Errorf("%s可能没有改成：和电脑上的 Codex App 断开了（%v），会话里显示的是它现在的设置", what, err)
	}
	var updated struct {
		Applied bool `json:"applied"`
	}
	if json.Unmarshal(f.Result, &updated) != nil || !updated.Applied {
		return "", refusal("codex_refused", "Codex App 没有接受这个"+what, nil)
	}
	f, err = c.request("thread-follower-read-model-settings", codexConversationParams{ConversationID: src.thread}, owner.HandledByClient)
	var now struct {
		Settings *struct {
			Model           *string `json:"model"`
			ReasoningEffort *string `json:"reasoningEffort"`
		} `json:"settings"`
	}
	if err != nil || json.Unmarshal(f.Result, &now) != nil || now.Settings == nil {
		return "", fmt.Errorf("%s可能没有改成：Codex App 没有读回设置", what)
	}
	if model != "" && (now.Settings.Model == nil || *now.Settings.Model != model) {
		return "", fmt.Errorf("模型可能没有改成：Codex App 读回的模型不是 %s", model)
	}
	if effort != "" && (now.Settings.ReasoningEffort == nil || *now.Settings.ReasoningEffort != effort) {
		return "", fmt.Errorf("思考强度可能没有改成：Codex App 读回的设置不是 %s", effort)
	}
	if now.Settings.ReasoningEffort != nil {
		read = strings.TrimSpace(*now.Settings.ReasoningEffort)
	}
	return read, nil
}
