package node

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/acceptloop"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// standbyAway is what standby says it cannot do.
const standbyAway = "the manager is not connected to this computer"

// standbyHold is how long after the manager went away hooks that wait on the phone are told to retry.
var standbyHold = 10 * time.Minute

// holdsForPhone: the hook would wait on the phone if the manager were there (asksPhone), so in standby it is told to
// retry. A Bash PreToolUse waits only for the assistant's gated commands, which standby cannot tell: it goes on.
func holdsForPhone(in hookInput, req sockRequest) bool {
	if req.ReportOnly || req.Attempt == "" || !asksPhone(in) {
		return false
	}
	return !(in.HookEventName == "PreToolUse" && in.ToolName == "Bash")
}

// spooled says whether standby keeps a hook's event: what the node reports to the manager (notifyHookEvent). A
// resumed hook was reported by the node it first reached; a global report-only one only for the events it reports.
func spooled(in hookInput, req sockRequest) bool {
	if req.Resume || !validID(in.SessionID) {
		return false
	}
	return !req.ReportOnly || reportedEvent(in)
}

// standby answers node.sock while no manager connection is served (Attach). It listens only where nothing else
// answers: a `node --stdio` that serves by itself (no resident node reached in time) keeps the socket, and standby
// takes it once that one is gone.
type standby struct {
	sp     *spool
	reload *ResidentReload
	logf   func(string, ...any)
	now    func() time.Time
	// retry is how often standby looks whether it can (or still does) own node.sock while it is wanted.
	retry time.Duration
	// afterAsk, in tests only, runs between asking whether anything answers on node.sock and taking it.
	afterAsk func()

	owner *socketOwner

	mu      sync.Mutex
	ctx     context.Context // nil while unwanted
	cancel  context.CancelFunc
	ln      *socketView
	conns   sync.WaitGroup
	healthy time.Time // the manager was last there for a while (or the resident node started)
}

func newStandby(sp *spool, logf func(string, ...any)) *standby {
	if sp != nil && sp.logf == nil {
		sp.logf = logf
	}
	return &standby{sp: sp, logf: logf, now: time.Now, retry: 5 * time.Second,
		owner: &socketOwner{lockPath: AttachSocketPath() + ".run"}}
}

// want makes standby answer node.sock from now on (as soon as nothing else does).
func (s *standby) want() {
	s.mu.Lock()
	if s.ctx != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx, s.cancel = ctx, cancel
	if s.healthy.IsZero() {
		s.healthy = s.now()
	}
	s.mu.Unlock()
	s.tryListen(ctx)
	go s.loop(ctx)
}

// managerSeen: a manager connection was served for a while, until at; the hold counts from there.
func (s *standby) managerSeen(at time.Time) {
	s.mu.Lock()
	s.healthy = at
	s.mu.Unlock()
}

// unwant stops standby (a manager connection's Node takes node.sock) and waits for the requests it took.
func (s *standby) unwant() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
		s.ctx, s.cancel = nil, nil
	}
	s.closeLocked()
	s.mu.Unlock()
	s.conns.Wait()
}

func (s *standby) loop(ctx context.Context) {
	t := time.NewTicker(s.retry)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.check(ctx)
		}
	}
}

func (s *standby) check(ctx context.Context) {
	s.mu.Lock()
	if s.ctx != ctx {
		s.mu.Unlock()
		return
	}
	if s.ln != nil && !s.ln.matchesPath() {
		// Let a peer already replacing the path finish before we try again.
		s.closeLocked()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.tryListen(ctx)
}

func (s *standby) closeLocked() {
	if s.ln != nil {
		_ = s.ln.Close()
		s.ln = nil
	}
}

func (s *standby) tryListen(ctx context.Context) {
	s.mu.Lock()
	skip := s.ctx != ctx || s.ln != nil
	s.mu.Unlock()
	if skip {
		return
	}
	if err := s.owner.write(ctx, 0, func() error {
		view, err := s.owner.listenLocked(ctx, nodeclient.SocketPath(), true, nil, answersPing, s.afterAsk)
		if err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.ctx != ctx {
			_ = view.Close()
			return nil
		}
		s.serveOn(view)
		return nil
	}); err != nil && ctx.Err() == nil {
		s.logf("standby socket: %v", err)
	}
}

// serveOn starts standby's accept loop under s.mu.
func (s *standby) serveOn(ln *socketView) {
	s.ln = ln
	clearRestartMark()
	go acceptloop.Run(context.Background(), ln, s.logf, func(c net.Conn) {
		s.mu.Lock()
		current := s.ln == ln
		if current {
			s.conns.Add(1) // under mu: unwant's Wait sees every request taken before it closed ln
		}
		s.mu.Unlock()
		if !current {
			c.Close()
			return
		}
		go func() {
			defer s.conns.Done()
			s.serve(c)
		}()
	})
}

// A listener can accept connections into its backlog after it has stopped
// serving requests. Standby yields only to one answering the node ping.
func answersPing(c net.Conn) bool {
	_ = c.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write([]byte(`{"kind":"ping"}` + "\n")); err != nil {
		return false
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	return err == nil && len(line) > 1
}

func (s *standby) listening() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ln != nil
}

// holding: the manager was there less than standbyHold ago, so a hook that would wait on the phone is told to retry
// (each one for at most nodeclient.ResumeWait). A manager that only flaps (connections shorter than a minute) does not
// renew it.
func (s *standby) holding() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now().Sub(s.healthy) < standbyHold
}

func (s *standby) serve(c net.Conn) {
	defer c.Close()
	// A retained Windows socket can still admit a sandbox after its Node
	// disconnects. Standby has no Agent identity to authorize its requests.
	if restricted, err := readonlySocketRestricted(c); err != nil || restricted {
		return
	}
	_ = c.SetDeadline(time.Now().Add(2 * time.Second)) // a request is one short line; unwant waits for this
	r := bufio.NewReader(c)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var req sockRequest
	if json.Unmarshal(line, &req) != nil {
		return
	}
	if strings.HasPrefix(req.Kind, "bundle_update.") {
		_ = c.SetDeadline(time.Time{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			_, _ = r.ReadByte()
			cancel()
		}()
		resp, postWrite, _ := handleBundleSockRequest(ctx, s.reload, req)
		b, _ := json.Marshal(resp)
		if written, err := c.Write(append(b, '\n')); err == nil && written == len(b)+1 && postWrite != nil {
			postWrite()
		}
		return
	}
	b, _ := json.Marshal(s.answer(req))
	_, _ = c.Write(append(b, '\n'))
}

// answer is standby's reply to req (one line on the socket, what a Node would answer when it could).
func (s *standby) answer(req sockRequest) any {
	if strings.HasPrefix(req.Kind, "net.") {
		return standbyNetAnswer(req.Kind)
	}
	switch req.Kind {
	case "hook":
		var in hookInput
		if json.Unmarshal(req.Input, &in) != nil {
			return map[string]any{"output": nil}
		}
		if spooled(in, req) {
			s.keep("hook", req)
		}
		if holdsForPhone(in, req) && s.holding() {
			return map[string]any{"retry": true} // the hook asks again; the manager is likely back soon
		}
		return map[string]any{"output": nil} // the terminal decides, as with no manager at all
	case "hook.decided":
		return map[string]any{"ok": true, "standby": true}
	case "ping": // which program and build answer, as a Node's does: persona-link node switch waits for it
		return map[string]any{"ok": true, "standby": true, "program": residentProgram.Load(), "version": residentVersion.Load(), "pid": pidPayload()}
	case "ask":
		if req.Attempt != "" && s.holding() {
			return nodeclient.AskReply{Retry: true}
		}
		return nodeclient.AskReply{Status: nodeclient.AskUnavailable, Error: standbyAway}
	case "notify":
		var nr nodeclient.NotifyRequest
		if json.Unmarshal(req.Input, &nr) != nil {
			return nodeclient.NotifyReply{Error: "bad request"}
		}
		if strings.TrimSpace(nr.Title) == "" && strings.TrimSpace(nr.Body) == "" {
			return nodeclient.NotifyReply{Error: "the notification is empty"}
		}
		if err := s.keep("notify", req); err != nil {
			return nodeclient.NotifyReply{Error: "could not keep it for the manager: " + err.Error()}
		}
		return nodeclient.NotifyReply{Queued: true}
	case "mcp.tools": // an older `personad mcp` (no away_ok): what a node says when it cannot reach its manager
		if !req.AwayOK {
			return map[string]any{"tools": []proto.Tool{}, "error": standbyAway}
		}
	case "mcp.call":
		if !req.AwayOK {
			return proto.TextResult("Persona hub error: "+standbyAway+"; the call was not run", true)
		}
	}
	return map[string]any{"away": true} // the client takes it for no node (nodeclient.dial)
}

func (s *standby) keep(kind string, req sockRequest) error {
	dropped, err := s.sp.add(spoolEntry{ID: newUUID(), At: s.now().UTC(), Kind: kind, Request: req})
	if err != nil {
		s.logf("standby: keep %s: %v", kind, err)
	} else if dropped > 0 {
		s.logf("standby: spool full, dropped the %d oldest", dropped)
	}
	return err
}
