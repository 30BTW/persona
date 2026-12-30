package codexdesktop

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// Driver sends messages, answers, stops and settings to the chats of the Codex App on this computer: over the App's bus,
// or through its own queue when the bus is away.
type Driver struct {
	chats Chats
	logf  func(format string, args ...any)
}

// NewDriver is the driver of the chats a node lists.
func NewDriver(chats Chats, logf func(format string, args ...any)) *Driver {
	return &Driver{chats: chats, logf: logf}
}

// Chats is what the driver reads of the node's record of the App's chats, and what it tells the node of its sends.
type Chats interface {
	// TurnState is whether the App runs a turn in src now, and a mark that changes whenever the App writes to its turns.
	TurnState(ctx context.Context, src Source) (working bool, mark string)
	// QueuePaused is whether src's latest turn was interrupted: the App's queue then waits for a turn started there.
	QueuePaused(ctx context.Context, src Source) bool
	// Queued notes that the App's queue has the message clientID of src.
	Queued(src Source, clientID string)
	// Undelivered notes that a message answered as queued did not go in, or may not have (err); answer is what its
	// sender is told.
	Undelivered(src Source, clientID string, err, answer error)
	// Changed asks for the App's chats to be listed again.
	Changed()
}

// ChatTurn is the interrupter of the chat src. The App answers that it took the request, not that the turn ended.
func (n *Driver) ChatTurn(src Source) agentexec.Interrupter { return chatTurn{n, src} }

// Order is a chat's place in line, held while one answer is sent: no message of the chat starts a turn meanwhile.
type Order struct {
	driver  *Driver
	thread  *Thread
	mark    string
	working bool
}

// InOrder runs submit once no other send to src is under way.
func (n *Driver) InOrder(ctx context.Context, src Source, submit func(Order) error) error {
	t := DesktopQueue.ThreadFor(src)
	t.send.Lock()
	defer t.send.Unlock()
	working, mark := n.chats.TurnState(ctx, src)
	return submit(Order{driver: n, thread: t, mark: mark, working: working})
}

// Waiting is whether messages of the chat wait for its turn to end.
func (o Order) Waiting() bool { return len(o.thread.held) != 0 }

// Working is whether the App runs a turn in the chat.
func (o Order) Working() bool { return o.working }

// JustStarted is whether a turn was started here a moment ago and the App has written nothing of it yet.
func (o Order) JustStarted() bool { return o.thread.recentlyStarted(o.mark) }

// Start runs a turn of text in the chat.
func (o Order) Start(ctx context.Context, text string) error {
	return o.thread.start(ctx, o.driver, []Message{{text: text}}, o.mark)
}

// Process is one Codex process of this computer.
type Process struct {
	pid     int
	home    string
	desktop bool
	// endpoint is where an app-server listens; "" for one on standard input and for every other process.
	endpoint string
}

// NewProcess builds one scanned process.
func NewProcess(pid int, home string, desktop bool, endpoint string) Process {
	return Process{pid: pid, home: home, desktop: desktop, endpoint: endpoint}
}

// codexError is a request the App's own app-server answered with an error.
type codexError struct {
	code    int
	message string
}

func (e *codexError) Error() string { return e.message }

// NewRPCError builds the error of a request the app-server answered with one: code, and its own words.
func NewRPCError(code int, message string) error { return &codexError{code: code, message: message} }
