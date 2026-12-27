package sessionexec

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// startOpKeep is how long a finished op_id is answered from memory (matching the 24h held-start expiry). The session's
// own record answers for it after that and across restarts.
const startOpKeep = 24 * time.Hour

// StartOps guards the starts of new Agents that carry an op_id against duplicates (#10674): one start of an op_id runs at
// a time, and one that started a session answers every later one. The zero value is ready to use.
type StartOps struct {
	mu  sync.Mutex
	ops map[string]*startOp
	now func() time.Time // tests
}

// startOp is one start: done is closed once it ended, and only one that started a session stays in the log.
type startOp struct {
	done    chan struct{}
	session *proto.Session
	at      time.Time
}

func (l *StartOps) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *StartOps) pruneLocked(now time.Time) {
	for id, op := range l.ops {
		if op.session != nil && now.Sub(op.at) > startOpKeep {
			delete(l.ops, id)
		}
	}
}

// Begin gives the session that opID already started, or finish for the caller that is to start it now. While another call
// starts opID it waits for that one to end and looks again. finish must be called once: with the started session, or with
// nil when the start failed or its outcome is unknown, which releases opID for a retry. recorded looks opID up in the
// session records; it runs under the log's lock and must not call back into the log.
func (l *StartOps) Begin(ctx context.Context, opID string, recorded func() (proto.Session, bool)) (existing *proto.Session, finish func(*proto.Session), err error) {
	for {
		existing, running, finish := l.begin(opID, recorded)
		if running == nil {
			return existing, finish, nil
		}
		select {
		case <-running:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

// begin is one look of Begin: the session, the end of the start that runs now, or finish.
func (l *StartOps) begin(opID string, recorded func() (proto.Session, bool)) (*proto.Session, <-chan struct{}, func(*proto.Session)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	l.pruneLocked(now)
	if l.ops == nil {
		l.ops = map[string]*startOp{}
	}
	op := l.ops[opID]
	if op == nil {
		op = &startOp{done: make(chan struct{})}
		l.ops[opID] = op
		s, ok := recorded()
		if !ok {
			return nil, nil, func(s *proto.Session) { l.finish(opID, op, s) }
		}
		op.session, op.at = &s, now
		close(op.done)
	}
	if op.session == nil {
		return nil, op.done, nil
	}
	s := *op.session
	return &s, nil, nil
}

func (l *StartOps) finish(opID string, op *startOp, s *proto.Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s != nil && s.SessionID != "" {
		started := *s
		op.session, op.at = &started, l.clock()
	} else {
		delete(l.ops, opID)
	}
	close(op.done)
}

// State is the session opID started ("" none that is known here) and whether a start of it runs now.
func (l *StartOps) State(opID string) (session string, running bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(l.clock())
	switch op := l.ops[opID]; {
	case op == nil:
		return "", false
	case op.session == nil:
		return "", true
	default:
		return op.session.SessionID, false
	}
}

// MayHaveStarted is err, which refuses a start that its runtime had answered, with the outcome said to be unknown.
func MayHaveStarted(err error) error {
	refused, ok := errors.AsType[*rpc.Error](err)
	if !ok {
		return err
	}
	out := *refused
	out.Data = mergeDeliveredUnknown(refused.Data)
	return &out
}
