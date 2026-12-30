// Package botlink owns the Feishu bot's API client, bot identity and long
// connection generations. At most one connection Run is alive at a time, and a
// replacement starts only after the old Run exited (bounded) or the owner gave
// up waiting. The extmgr root computes the desired client/enabled target from
// settings and credentials; this package keeps the three pieces of state together.
//
//persona:layer application
package botlink

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
)

// Conn is one Feishu long-connection generation.
type Conn interface {
	State() botcard.ConnState
	Run(ctx context.Context)
}

// DefaultExitTimeout bounds the wait for an old Run after cancel. A healthy
// connection exits at once; the bound only covers a stuck shutdown. On timeout
// no new generation starts and the root's existing restart triggers recover it.
const DefaultExitTimeout = 10 * time.Second

// Target is the desired API client and connection state the root computed.
type Target struct {
	client botport.Client
	on     bool
}

// TargetOf builds a target; on false stops the connection.
func TargetOf(client botport.Client, on bool) Target {
	return Target{client: client, on: on}
}

// Client is the desired API client.
func (t Target) Client() botport.Client { return t.client }

// Link is the single owner of the bot's client, info and connection.
type Link struct {
	wait    time.Duration
	logf    func(string, ...any)
	newConn func(botport.Client) Conn
	gate    sync.Mutex // serializes replacements; never held while waiting on the data mutex
	mu      sync.Mutex
	client  botport.Client
	info    botcard.BotInfo
	cur     *generation
	issue   string
}

type generation struct {
	conn   Conn
	cancel context.CancelFunc
	done   chan struct{}
}

// New builds a Link. wait bounds the wait for an old Run after cancellation;
// newConn builds the connection for a client (the root supplies its handler).
func New(logf func(string, ...any), wait time.Duration, newConn func(botport.Client) Conn) *Link {
	return &Link{logf: logf, wait: wait, newConn: newConn}
}

// Client is the current REST client (nil when unavailable).
func (l *Link) Client() botport.Client {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.client
}

// Info is the bot identity read after the current connection started.
func (l *Link) Info() botcard.BotInfo {
	if l == nil {
		return botcard.BotInfo{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.info
}

// Current is the active connection generation's Conn, nil after Stop/disabled.
func (l *Link) Current() Conn {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cur == nil {
		return nil
	}
	return l.cur.conn
}

// SetClient publishes the REST client synchronously, so callers can use it
// before the connection generation finishes starting. Another client ends the
// running connection first: what it still delivers is for a client that is
// gone, and an ended connection acknowledges nothing, so the platform delivers
// it again. Replace waits for its end.
func (l *Link) SetClient(client botport.Client) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cur != nil && l.client != client {
		l.cur.cancel()
	}
	l.client = client
}

// SetInfo stores bot identity after the host refreshes it, and in tests.
func (l *Link) SetInfo(info botcard.BotInfo) {
	l.mu.Lock()
	l.info = info
	l.mu.Unlock()
}

// Replace cancels the current generation, waits up to wait for its Run to
// return (outside the lock), re-fetches the target via fetch, swaps the client
// and starts a new connection when the target is on. It clears the bot identity
// at the start so a new app never shows the previous name briefly. On timeout it
// starts nothing and records the issue; fetch is not called.
func (l *Link) Replace(base context.Context, fetch func() Target) bool {
	if base == nil {
		return false
	}
	l.gate.Lock()
	defer l.gate.Unlock()

	l.mu.Lock()
	old := l.cur
	l.info = botcard.BotInfo{} // the bot may be another app now
	if old != nil {
		old.cancel()
	}
	l.mu.Unlock()

	if old != nil {
		select {
		case <-old.done:
		case <-base.Done():
			l.mu.Lock()
			if l.cur == old {
				l.cur = nil
			}
			l.mu.Unlock()
			return false
		case <-time.After(l.wait):
			issue := "the previous Feishu connection did not stop within " + l.wait.String() + "; no new connection was started"
			l.mu.Lock()
			l.issue = issue
			l.mu.Unlock()
			if l.logf != nil {
				l.logf("bots: %s", issue)
			}
			return false
		}
	}

	target := fetch()
	l.mu.Lock()
	l.client = target.client
	l.issue = ""
	if !target.on {
		l.cur = nil
		l.mu.Unlock()
		return false
	}
	conn := l.newConn(target.client)
	if conn == nil {
		l.cur = nil
		l.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(base)
	gen := &generation{conn: conn, cancel: cancel, done: make(chan struct{})}
	l.cur = gen
	l.mu.Unlock()
	go func() {
		defer close(gen.done)
		conn.Run(ctx)
	}()
	go l.readInfo(ctx, target.client, gen)
	return true
}

// readInfo fetches the bot's own identity once and publishes it for this
// generation only.
func (l *Link) readInfo(ctx context.Context, client botport.Client, gen *generation) {
	if client == nil {
		return
	}
	ictx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	info, err := client.BotInfo(ictx)
	if err != nil {
		if l.logf != nil {
			l.logf("bots: bot info: %v", err)
		}
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// Replace cancels a generation and clears info under this lock, but leaves it current until its Run returns.
	if l.cur == gen && ctx.Err() == nil {
		l.info = info
	}
}

// Status is the read-only projection the bot settings view needs. It has no
// exported fields; the root reads it through the accessors.
type Status struct {
	hasConnection bool
	connected     bool
	err           string
	lastEvent     time.Time
}

func (s Status) HasConnection() bool  { return s.hasConnection }
func (s Status) Connected() bool      { return s.connected }
func (s Status) Error() string        { return s.err }
func (s Status) LastEvent() time.Time { return s.lastEvent }

// Status returns the current connection state, including a pending replacement
// issue as the error when the connection itself has none.
func (l *Link) Status() Status {
	if l == nil {
		return Status{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	st := Status{err: l.issue}
	if l.cur != nil {
		state := l.cur.conn.State()
		st.hasConnection = true
		st.connected = state.Connected
		if state.Error != "" {
			st.err = state.Error
		}
		st.lastEvent = state.LastEvent
	}
	return st
}
