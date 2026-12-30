// Package codexdesktop drives the chats of the Codex App: its message bus, its own queue, the messages that wait for a
// running turn, and what the App's files say of its chats and projects. The node tells it a chat's turn through Chats.
//
//persona:layer library
package codexdesktop

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Hold timing defaults. Tests lower the poll/grace values through the exported
// variables so the state machine stays deterministic and fast.
var (
	// HoldPoll is how often a waiting message looks whether its turn ended.
	HoldPoll = time.Second
	// HoldMax is how long a message waits for a turn to end before it is dropped.
	HoldMax = 12 * time.Hour
	// StartGrace is how long a turn the node started counts as running while the
	// App has written nothing of it.
	StartGrace = 20 * time.Second
)

// Source identifies one Codex App thread on one home directory. Path is the
// rollout file when known (empty for history-db-only chats). Its fields stay
// unexported; NewSource builds it for the node bridge and the accessors let a
// Host implementation read the coordinates.
type Source struct {
	home   string
	thread string
	path   string
}

// NewSource builds a thread source.
func NewSource(home, thread, path string) Source {
	return Source{home: home, thread: thread, path: path}
}

// Home is the Codex home directory.
func (s Source) Home() string { return s.home }

// Thread is the Codex thread id.
func (s Source) Thread() string { return s.thread }

// Path is the rollout file path (empty for history-db-only chats).
func (s Source) Path() string { return s.path }

// Key is the map key for a source: home and thread are enough.
func (s Source) Key() string { return s.home + "\x00" + s.thread }

// Message is one outbound message held for a busy App thread.
type Message struct {
	onceID   assistantwire.RelayOnceID
	text     string
	paths    []string // pictures saved on this computer
	clientID string   // stable clientUserMessageId across held/native-queue fallback
	lang     i18n.Lang
}

// NewMessage builds an outbound message for the node bridge.
func NewMessage(onceID assistantwire.RelayOnceID, text string, paths []string, clientID string, lang i18n.Lang) Message {
	return Message{onceID: onceID, text: text, paths: paths, clientID: clientID, lang: lang}
}

// Thread is the engine's side of one App thread: what waits for its turn to end
// and the last turn it started.
type Thread struct {
	send      sync.Mutex // one decision and start at a time for the thread
	src       Source
	held      []Message
	waiting   bool // a goroutine delivers held once the turn ends
	startedAt time.Time
	startMark string
}

// RecentlyStartedAt is the pure timing predicate for a turn the node started
// moments ago: same turn mark inside the start grace.
func RecentlyStartedAt(startedAt time.Time, startMark, mark string, now time.Time, grace time.Duration) bool {
	return !startedAt.IsZero() && now.Sub(startedAt) < grace && mark == startMark
}

// CoalesceAppend appends m unless it carries a non-empty OnceID already present
// in held. It returns the resulting slice and duplicated=true for a retry of the
// same relay delivery.
func CoalesceAppend(held []Message, m Message) (next []Message, duplicated bool) {
	if m.onceID != "" {
		for _, h := range held {
			if h.onceID == m.onceID {
				return held, true
			}
		}
	}
	return append(held, m), false
}

// Held returns the currently coalesced messages waiting for the turn to end.
func (t *Thread) Held() []Message { return t.held }

// SeedHeld replaces the held batch and waiting flag. The node adapter uses it
// to restore a held thread in its white-box delivery tests; production pushes
// through SendOrHold.
func (t *Thread) SeedHeld(msgs []Message, waiting bool) {
	t.send.Lock()
	t.held, t.waiting = msgs, waiting
	t.send.Unlock()
}

// HoldQueue is the process-wide set of per-thread hold states.
type HoldQueue struct {
	mu sync.Mutex
	m  map[string]*Thread
}

// NewHoldQueue constructs an empty queue.
func NewHoldQueue() *HoldQueue { return &HoldQueue{} }

// ThreadFor returns the thread state for src, creating it on first use.
func (q *HoldQueue) ThreadFor(src Source) *Thread {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.m == nil {
		q.m = map[string]*Thread{}
	}
	t := q.m[src.Key()]
	if t == nil {
		t = &Thread{src: src}
		q.m[src.Key()] = t
	}
	return t
}

// Reset drops every thread (tests and process teardown).
func (q *HoldQueue) Reset() {
	q.mu.Lock()
	q.m = map[string]*Thread{}
	q.mu.Unlock()
}

// TurnInput is one typed element of a Codex app-server turn input slice.
type TurnInput interface{ turnInput() }

// turnTextInput is a text element carrying the empty text_elements array the
// App server expects for a plain turn.
type turnTextInput struct {
	Type         string `json:"type"`
	Text         string `json:"text"`
	TextElements []any  `json:"text_elements"`
}

func (turnTextInput) turnInput() {}

// turnImageInput is a local image element referenced by its saved path.
type turnImageInput struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

func (turnImageInput) turnInput() {}

// TurnInputs builds the ordered typed input for a batch of held messages: all
// texts joined into one text element, then every attached image in order.
func TurnInputs(msgs []Message) []TurnInput {
	var texts []string
	var paths []string
	for _, m := range msgs {
		if m.text != "" {
			texts = append(texts, m.text)
		}
		paths = append(paths, m.paths...)
	}
	input := make([]TurnInput, 0, len(texts)+len(paths))
	if len(texts) > 0 {
		input = append(input, turnTextInput{
			Type:         "text",
			Text:         joinTexts(texts),
			TextElements: []any{},
		})
	}
	for _, p := range paths {
		input = append(input, turnImageInput{Type: "localImage", Path: p})
	}
	return input
}

func joinTexts(texts []string) string {
	out := ""
	for i, t := range texts {
		if i > 0 {
			out += "\n\n"
		}
		out += t
	}
	return out
}

// A message for a Codex App chat that is running a turn waits on the node and is delivered once, when the turn ends.
//
// The App's bus has only one way in for a follower: thread-follower-start-turn. The owning window passes it on as a
// turn/start, which Codex steers into the running turn (start_or_steer_turn), and the App then runs the same message
// again as a new turn when the running one ends: the agent got it twice (a reply mid-turn, then the whole question
// again). So nothing is started in a running turn here. The message waits until the turn ends and then goes in as a turn
// of its own, all that waited for the thread together, in the order sent. The send answers `queued`, as a runtime's
// steer behind a running turn does (#8097).
//
// A turn the node started counts as running from the request until the App writes it down (StartGrace),
// so a second message right after the first waits too, rather than being steered into the turn the first started.
// What waits lives in this process: a node that stops before the turn ends drops it (logged). The timing
// knobs are HoldPoll, HoldMax and StartGrace, which tests shorten.

const codexDesktopDeliveryUnknownKey = "apierr-apierr.computer_delivery_unknown_here"

// DesktopQueue holds what waits for every chat of this computer. It outlives the connection to the hub, and the Node made
// for each: a message held before a reconnect still goes in first, and once.
var DesktopQueue = NewHoldQueue()

// SendOrHoldCodexDesktop starts a turn with m in src's thread, enqueues it through the native thread queue when the
// legacy follower bus is absent, or holds m until the turn running on the legacy bus ends.
func (n *Driver) SendOrHoldCodexDesktop(ctx context.Context, src Source, m Message) error {
	t := DesktopQueue.ThreadFor(src)
	t.send.Lock()
	defer t.send.Unlock()
	t.src = src
	if m.clientID == "" {
		if id := sessionexec.SendTrace(ctx); id != "" {
			m.clientID = id
		} else {
			m.clientID = newUUID()
		}
	}
	if len(t.held) == 0 {
		// The probe sends no request, so any failure here is safe to route to the native queue.
		// This includes homes whose control socket path is too long for the platform.
		probeCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		conn, dialErr := dialCodexDesktopBus(probeCtx, src.home)
		cancel()
		if dialErr == nil {
			conn.Close()
		} else {
			n.logf("codex app %s: follower bus unavailable: %v", src.thread, dialErr)
			if cli := CodexDesktopQueueCLI(src.home); cli != "" {
				enqueueCtx := sessionexec.WithSendTrace(ctx, m.clientID)
				return n.EnqueueCodexDesktop(enqueueCtx, cli, src, TurnInputs([]Message{m}))
			}
			return CodexDesktopUnavailable(ctx)
		}
	}
	working, mark := n.chats.TurnState(ctx, src)
	if len(t.held) > 0 || working || t.recentlyStarted(mark) {
		// A busy turn can outlive the node receipt cache. Only suppress a retry while its copy is held.
		m.lang = i18n.From(ctx)
		t.held, _ = CoalesceAppend(t.held, m)
		if !t.waiting {
			t.waiting = true
			go n.DeliverHeldCodexDesktop(t)
		}
		sessionexec.MarkQueued(ctx, false)
		return nil
	}
	return t.start(sessionexec.WithSendTrace(ctx, m.clientID), n, []Message{m}, mark)
}

// recentlyStarted: the node started a turn here a moment ago and the App has written nothing since.
func (t *Thread) recentlyStarted(mark string) bool {
	return RecentlyStartedAt(t.startedAt, t.startMark, mark, time.Now(), StartGrace)
}

// start runs one turn with msgs; t.Send is held.
func (t *Thread) start(ctx context.Context, n *Driver, msgs []Message, mark string) error {
	err := n.StartCodexDesktopTurn(ctx, t.src, TurnInputs(msgs))
	var re *rpc.Error
	if err == nil || !errors.As(err, &re) || deliveredOf(re) != deliveredNone { // it may have started
		t.startedAt, t.startMark = time.Now(), mark
	}
	return err
}

// DeliverHeldCodexDesktop waits for the turn to end and records failures on the original sends.
func (n *Driver) DeliverHeldCodexDesktop(t *Thread) error {
	deadline := time.Now().Add(HoldMax)
	tick := time.NewTicker(HoldPoll)
	defer tick.Stop()
	for range tick.C {
		t.send.Lock()
		working, mark := n.chats.TurnState(context.Background(), t.src)
		if working || t.recentlyStarted(mark) {
			if time.Now().Before(deadline) {
				t.send.Unlock()
				continue
			}
			err := refusal("codex_read_only", fmt.Sprintf("Codex queued messages were not delivered: the conversation stayed busy past %v", HoldMax), nil)
			n.undelivered(t, t.held, err)
			t.held, t.waiting = nil, false
			t.send.Unlock()
			return err
		}
		msgs := t.held
		t.held, t.waiting = nil, false
		if len(msgs) > 0 {
			deliverCtx := sessionexec.WithSendTrace(i18n.With(context.Background(), msgs[0].lang), msgs[0].clientID)
			if err := t.start(deliverCtx, n, msgs, mark); err != nil {
				err = uncertain(err)
				n.undelivered(t, msgs, err)
				t.send.Unlock()
				return err
			}
		}
		t.send.Unlock()
		return nil
	}
	return nil
}

// undelivered tells the node which held messages did not go in, each in the words its sender reads; t.send is held.
func (n *Driver) undelivered(t *Thread, msgs []Message, err error) {
	for _, m := range msgs {
		n.chats.Undelivered(t.src, m.clientID, err, codexDesktopDeliveryError(i18n.With(context.Background(), m.lang), err))
	}
	n.chats.Changed()
}

func codexDesktopDeliveryError(ctx context.Context, err error) error {
	if maybeDelivered(err) {
		return uncertain(errors.New(i18n.T(i18n.From(ctx), codexDesktopDeliveryUnknownKey)))
	}
	if errors.Is(err, errCodexDesktopQueuePaused) {
		return codexDesktopQueuePausedError(ctx)
	}
	return CodexDesktopUnavailable(ctx)
}
