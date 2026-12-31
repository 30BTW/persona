package nodecua

// persona_control_client.go is the Go side of the first-party persona_native control backend (PR1). It speaks the
// versioned newline-delimited JSON control protocol over the same authenticated Persona Input helper socket family
// (private 0600 socket + one-time token, established by screenport.DialHelper), validates every write against the
// single-writer arbiter, and reuses the existing protected-app rules, secret-fill ticket and screenshot frame tracker.
//
// The helper is macOS-only; on Linux and in trimmed tests the dialer is nil or a net.Pipe fake, so the protocol and
// state machine remain fully testable without a Mac.

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

// controlDialer opens one authenticated control connection. The composition root wires it to screenport.DialHelper
// with the Persona Input helper path and --control. Nil means the backend is unavailable on this node.
type controlDialer interface {
	DialControl(ctx context.Context) (net.Conn, error)
}

var (
	controlDialerMu sync.RWMutex
	dialerHost      controlDialer
)

// SetControlDialer installs the node-core dialer. Called once by the composition root; nil clears it.
func SetControlDialer(d controlDialer) {
	controlDialerMu.Lock()
	defer controlDialerMu.Unlock()
	dialerHost = d
}

func currentControlDialer() controlDialer {
	controlDialerMu.RLock()
	defer controlDialerMu.RUnlock()
	return dialerHost
}

// controlHello is the helper's first JSON line after the token handshake.
type controlHello struct {
	Type            string `json:"type"`
	ProtocolVersion int    `json:"control_protocol_version"`
	PID             int    `json:"pid,omitempty"`
	Accessibility   string `json:"accessibility,omitempty"`
}

// controlWireRequest is one newline-delimited request to the helper.
type controlWireRequest struct {
	Type string `json:"type"` // "request"
	ID   int64  `json:"id"`
	proto.PersonaControlRequest
}

// controlWireResponse is the helper's answer. Image bytes travel base64 so the socket stays JSON lines.
type controlWireResponse struct {
	Type     string `json:"type"` // "result" or "error"
	ID       int64  `json:"id"`
	Error    string `json:"error,omitempty"`
	ImageB64 string `json:"image_b64,omitempty"`
	proto.PersonaControlResult
}

// controlSession is one persistent helper connection.
type controlSession struct {
	mu     sync.Mutex
	conn   net.Conn
	reader *bufio.Reader
	nextID int64
	hello  controlHello
}

func newControlSession(conn net.Conn) *controlSession {
	return &controlSession{conn: conn, reader: bufio.NewReaderSize(conn, 1<<20)}
}

// handshake reads and validates the helper hello. The token line was already verified by DialHelper.
func (s *controlSession) handshake() error {
	line, err := s.readline()
	if err != nil {
		return err
	}
	var hello controlHello
	if err := json.Unmarshal(line, &hello); err != nil {
		return fmt.Errorf("control hello: %w", err)
	}
	if hello.Type != "hello" {
		return fmt.Errorf("control hello type %q", hello.Type)
	}
	if hello.ProtocolVersion != controlProtocolVersion {
		return fmt.Errorf("control protocol version %d is not supported (want %d)", hello.ProtocolVersion, controlProtocolVersion)
	}
	s.hello = hello
	return nil
}

func (s *controlSession) readline() ([]byte, error) {
	line, err := s.reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(line) == 0 {
		return nil, io.EOF
	}
	return line, nil
}

// call sends one request and waits for its correlated response.
func (s *controlSession) call(ctx context.Context, req proto.PersonaControlRequest) (controlWireResponse, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	id := s.nextID
	wire := controlWireRequest{Type: "request", ID: id, PersonaControlRequest: req}
	body, err := json.Marshal(wire)
	if err != nil {
		return controlWireResponse{}, nil, err
	}
	if _, err := s.conn.Write(append(body, '\n')); err != nil {
		return controlWireResponse{}, nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = s.conn.SetReadDeadline(dl)
	}
	line, err := s.readline()
	_ = s.conn.SetReadDeadline(time.Time{})
	if err != nil {
		return controlWireResponse{}, nil, err
	}
	var resp controlWireResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return controlWireResponse{}, nil, err
	}
	if resp.ID != id {
		return controlWireResponse{}, nil, fmt.Errorf("control response id %d != %d", resp.ID, id)
	}
	if resp.Error != "" {
		return resp, nil, errors.New(resp.Error)
	}
	var img []byte
	if resp.ImageB64 != "" {
		if decoded, derr := base64.StdEncoding.DecodeString(resp.ImageB64); derr == nil {
			img = decoded
		}
	}
	return resp, img, nil
}

func (s *controlSession) close() {
	_ = s.conn.Close()
}

// controlService owns the arbiter and the lazily connected helper session.
type controlService struct {
	arbiter *arbiter

	sessMu        sync.Mutex
	sess          *controlSession
	accessibility string

	// protectedTarget is overridable in tests; production uses protectedapps.
	protectedTarget func(app string, pid, windowID int) bool
	// resolveAppByPID resolves a pid-only target to its app/bundle from the node's window/app list. Nil means
	// unavailable, and a pid-only tree read is then fail-closed. Tests inject a fake resolver.
	resolveAppByPID func(pid int) (app string, bundleID string)
}

var controlSvc = newControlService()

func newControlService() *controlService {
	return &controlService{arbiter: newArbiter(), protectedTarget: protectedAppName}
}

// ControlStatus builds the node's persona_control status without opening a connection.
func (s *controlService) ControlStatus(ctx context.Context) proto.PersonaControlStatus {
	_ = ctx
	status, leaseEpoch, humanEpoch, approvalRevision, treeRevision := s.arbiter.Status()
	out := proto.PersonaControlStatus{
		Backend:          personaNativeBackend,
		ProtocolVersion:  controlProtocolVersion,
		Arbiter:          status,
		LeaseEpoch:       leaseEpoch,
		HumanEpoch:       humanEpoch,
		ApprovalRevision: approvalRevision,
		TreeRevision:     treeRevision,
		DiffSupported:    false, // PR1 helper does not capture/return frames; frame diff arrives with the video helper.
	}
	s.sessMu.Lock()
	out.Accessibility = s.accessibility
	s.sessMu.Unlock()
	if dialer := currentControlDialer(); dialer != nil {
		if checker, ok := dialer.(interface{ ControlAvailable(context.Context) bool }); ok {
			out.Available = checker.ControlAvailable(ctx)
		} else {
			out.Available = true
		}
	}
	return out
}

// session returns a live helper connection, dialing and handshaking on first use.
func (s *controlService) session(ctx context.Context) (*controlSession, error) {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if s.sess != nil {
		return s.sess, nil
	}
	dialer := currentControlDialer()
	if dialer == nil {
		return nil, errors.New(controlCodeUnavailable)
	}
	conn, err := dialer.DialControl(ctx)
	if err != nil {
		return nil, err
	}
	sess := newControlSession(conn)
	if err := sess.handshake(); err != nil {
		sess.close()
		return nil, err
	}
	s.sess = sess
	s.accessibility = sess.hello.Accessibility
	return sess, nil
}

// callHelper opens (or reuses) the helper connection and performs one correlated request. Transport failures drop
// the session and fence the local lease so a dead helper can never leave Go believing a write is still valid.
func (s *controlService) callHelper(ctx context.Context, req proto.PersonaControlRequest) (*controlWireResponse, []byte, error) {
	sess, err := s.session(ctx)
	if err != nil {
		return nil, nil, err
	}
	resp, img, err := sess.call(ctx, req)
	if err != nil {
		s.dropSession()
		return nil, nil, err
	}
	return &resp, img, nil
}

// dropSession closes the connection after a transport failure and fences the local lease: the helper may have died,
// so its held-key/button state is released and the old epoch is closed; a later reconnect must acquire fresh.
func (s *controlService) dropSession() {
	s.sessMu.Lock()
	sess := s.sess
	s.sess = nil
	s.sessMu.Unlock()
	if sess != nil {
		sess.close()
	}
	_, epoch, _, _, _ := s.arbiter.Status()
	s.arbiter.Reconnect(epoch)
}

// Control validates and forwards one request without secret fill.
func (s *controlService) Control(ctx context.Context, req proto.PersonaControlRequest) (*proto.PersonaControlResult, error) {
	return s.control(ctx, req, nil)
}

// ControlWithSecrets is Control with the approved zero-plaintext fill ticket for this call.
func (s *controlService) ControlWithSecrets(ctx context.Context, req proto.PersonaControlRequest, secrets *proto.ComputerSecretFill) (*proto.PersonaControlResult, error) {
	return s.control(ctx, req, secrets)
}

func (s *controlService) control(ctx context.Context, req proto.PersonaControlRequest, secrets *proto.ComputerSecretFill) (*proto.PersonaControlResult, error) {
	target := controlTarget{App: req.App, PID: req.PID, WindowID: req.WindowID}

	switch req.Op {
	case "status":
		st := s.ControlStatus(ctx)
		return &proto.PersonaControlResult{OK: true, Op: req.Op, Status: &st}, nil

	case "open_lease":
		protected := s.protectedTarget(req.App, req.PID, req.WindowID)
		s.arbiter.SetProtected(protected)
		d := s.arbiter.Acquire(req.Session, target, req.ApprovalRevision)
		if !d.Accepted {
			return s.decisionResult(req.Op, d, nil), nil
		}
		// The helper keeps its own arbiter and enforces epochs for every write, so the lease must be forwarded
		// before any action. min_epoch lets a restarted helper realign its counter to the node's monotonic epoch.
		req.MinEpoch = d.LeaseEpoch
		resp, _, callErr := s.callHelper(ctx, req)
		if callErr != nil {
			s.arbiter.Release(d.LeaseEpoch)
			return s.unavailableResult(req.Op, callErr), nil
		}
		if !resp.OK {
			s.arbiter.Release(d.LeaseEpoch)
			return s.wireFailure(req.Op, resp), nil
		}
		if resp.LeaseEpoch != 0 {
			// Adopt the helper-assigned epoch so the two state machines stay aligned after a restart.
			s.arbiter.SyncLeaseEpoch(resp.LeaseEpoch)
			d.LeaseEpoch = resp.LeaseEpoch
		}
		return s.decisionResult(req.Op, d, nil), nil

	case "tree":
		// Defense in depth: never read a protected target's tree even if the hub gate was bypassed.
		app := req.App
		if app == "" && req.PID != 0 {
			if s.resolveAppByPID != nil {
				app, _ = s.resolveAppByPID(req.PID)
			}
			if app == "" {
				return &proto.PersonaControlResult{OK: false, Op: "tree", Code: controlCodeProtected,
					Reason: "target pid could not be resolved to a running app"}, nil
			}
		}
		if s.protectedTarget(app, req.PID, req.WindowID) {
			return &proto.PersonaControlResult{OK: false, Op: "tree", Code: controlCodeProtected,
				Reason: "protected app"}, nil
		}
		resp, img, err := s.callHelper(ctx, req)
		if err != nil {
			return s.unavailableResult(req.Op, err), nil
		}
		// The helper can refuse (e.g. it resolved the frontmost app and found it protected); never package
		// ok:false as a successful empty tree.
		if resp == nil || !resp.OK {
			return s.wireFailure(req.Op, resp), nil
		}
		if resp.Tree != nil {
			s.arbiter.SetTreeRevision(resp.Tree.Revision)
		}
		return s.wireResult(req.Op, *resp, img, req.Diff, req.Session, target), nil

	case "act", "batch":
		if req.Op == "batch" && req.Batch != nil {
			return s.executeBatch(ctx, req, target, secrets)
		}
		return s.executeWrite(ctx, req, target, secrets)

	case "preempt":
		d := s.arbiter.HumanPreempt()
		// Forward the preempt so the helper bumps its human epoch and releases its own HID state too.
		resp, _, err := s.callHelper(ctx, req)
		if err == nil && resp != nil && resp.OK {
			if len(resp.ReleasedModifiers) > 0 {
				d.ReleasedMods = resp.ReleasedModifiers
			}
			if len(resp.ReleasedButtons) > 0 {
				d.ReleasedButtons = resp.ReleasedButtons
			}
		} else if err != nil {
			s.dropSession()
		}
		return s.decisionResult(req.Op, d, nil), nil

	case "reconnect":
		epoch := req.LeaseEpoch
		if epoch == 0 {
			_, leaseEpoch, _, _, _ := s.arbiter.Status()
			epoch = leaseEpoch
		}
		d := s.arbiter.Reconnect(epoch)
		resp, _, err := s.callHelper(ctx, req)
		if err != nil {
			s.dropSession()
		} else if resp != nil && !resp.OK {
			return s.wireFailure(req.Op, resp), nil
		}
		return s.decisionResult(req.Op, d, nil), nil

	case "release", "release_lease", "close":
		epoch := req.LeaseEpoch
		if epoch == 0 {
			_, leaseEpoch, _, _, _ := s.arbiter.Status()
			epoch = leaseEpoch
		}
		d := s.arbiter.Release(epoch)
		// Best effort: local release must succeed even if the helper is gone; transport failure drops the session.
		if _, _, err := s.callHelper(ctx, req); err != nil {
			s.dropSession()
		}
		if req.Op == "close" {
			s.dropSession()
		}
		return s.decisionResult(req.Op, d, nil), nil

	default:
		return &proto.PersonaControlResult{OK: false, Op: req.Op, Code: controlCodeInvalidRequest,
			Reason: "unknown control op " + req.Op}, nil
	}
}

// executeWrite resolves optional secrets, validates every primitive through the arbiter and forwards the batch.
func (s *controlService) executeWrite(ctx context.Context, req proto.PersonaControlRequest, target controlTarget, secrets *proto.ComputerSecretFill) (*proto.PersonaControlResult, error) {
	actions := req.Actions
	if req.Action != nil {
		actions = append([]proto.PersonaControlAction{*req.Action}, actions...)
	}
	if len(actions) == 0 {
		return &proto.PersonaControlResult{OK: false, Op: req.Op, Code: controlCodeInvalidRequest,
			Reason: "no action"}, nil
	}

	// Approved secrets travel only via the one-time ticket, never through the model JSON or the arbiter trace.
	if secrets != nil {
		if err := resolveControlSecrets(secrets, actions, req.App); err != nil {
			return &proto.PersonaControlResult{OK: false, Op: req.Op, Code: "secret_unavailable", Reason: err.Error()}, nil
		}
	}

	treeRevision := req.TreeRevision
	if treeRevision == 0 {
		_, _, _, tr, _ := s.arbiter.Status()
		treeRevision = tr
	}
	// The hub may omit epochs/approvals; use the live lease so the helper gets a valid correlation epoch.
	epoch := req.LeaseEpoch
	if epoch == 0 {
		_, leaseEpoch, _, _, _ := s.arbiter.Status()
		epoch = leaseEpoch
	}
	approval := req.ApprovalRevision
	if approval == 0 {
		_, _, _, approvalRevision, _ := s.arbiter.Status()
		approval = approvalRevision
	}

	accepted := 0
	var lastDecision arbiterDecision
	for _, act := range actions {
		d := s.arbiter.BeginAction(epoch, approval, treeRevision, target,
			req.App, req.PID, req.WindowID, act)
		if !d.Accepted {
			res := s.decisionResult(req.Op, d, nil)
			res.Accepted = accepted
			return res, nil
		}
		// High-level ops down and up within the helper call; raw button/key down stay held until the matching up.
		hold := act.Op == "key_down" || act.Op == "button_down" || act.Op == "mouse_down"
		wireReq := req
		wireReq.LeaseEpoch = epoch
		wireReq.ApprovalRevision = approval
		wireReq.Action = &act
		wireReq.Actions = nil
		resp, img, callErr := s.callHelper(ctx, wireReq)
		if callErr != nil {
			if !hold {
				s.arbiter.EndAction(epoch, act.Modifiers, buttonsFor(act))
			}
			return s.unavailableResult(req.Op, callErr), nil
		}
		if resp != nil && !resp.OK {
			// The helper refused this primitive (e.g. stale epoch after preempt). Abort the batch immediately and
			// never count it as accepted; roll back the optimistic held set BeginAction recorded.
			s.arbiter.RollbackHold(epoch, act.Modifiers, buttonsFor(act))
			failure := s.wireFailure(req.Op, resp)
			failure.Accepted = accepted
			return failure, nil
		}
		if !hold {
			s.arbiter.EndAction(epoch, act.Modifiers, buttonsFor(act))
		}
		if resp != nil && resp.Tree != nil {
			s.arbiter.SetTreeRevision(resp.Tree.Revision)
		}
		accepted++
		lastDecision = d
		if req.Diff && len(img) > 0 && accepted == len(actions) && resp != nil {
			return s.wireResult(req.Op, *resp, img, true, req.Session, target), nil
		}
	}

	res := s.decisionResult(req.Op, lastDecision, nil)
	res.OK = true
	res.Accepted = accepted
	res.QueueDepth = len(actions)
	return res, nil
}

// resolveControlSecrets validates the ticket scope and binds values to fill actions by ref. The ticket is consumed
// only after the request's app and element refs are known valid; count/length mismatches are reported without
// leaking any value. Values never enter the arbiter trace or the result.
func resolveControlSecrets(sec *proto.ComputerSecretFill, actions []proto.PersonaControlAction, targetApp string) error {
	if sec == nil || sec.Ticket == "" {
		return errors.New("missing fill ticket")
	}
	if len(sec.Items) == 0 {
		return errors.New("fill ticket has no items")
	}
	if sec.App != "" && targetApp != "" && !sameAppScope(string(sec.App), targetApp) {
		return errors.New("fill ticket app does not match the target app")
	}
	wanted := make(map[string]bool, len(sec.Items))
	for _, item := range sec.Items {
		if item.Ref == "" {
			return errors.New("fill ticket item is missing its element ref")
		}
		if wanted[item.Ref] {
			return errors.New("duplicate fill ticket ref")
		}
		wanted[item.Ref] = true
	}
	for _, act := range actions {
		if act.Op != "fill" {
			continue
		}
		if act.Ref == "" {
			return errors.New("fill action is missing its element ref")
		}
		if !wanted[act.Ref] {
			return errors.New("no approved value for the target element")
		}
	}

	values := takeFill(sec.Ticket)
	if values == nil {
		return errors.New("the approved fill ticket is unknown or already used")
	}
	if len(values) != len(sec.Items) {
		return errors.New("fill value count does not match the ticket items")
	}
	byRef := map[string][]byte{}
	for i, item := range sec.Items {
		if item.Ref != "" && i < len(values) {
			byRef[item.Ref] = values[i]
		}
	}
	for i := range actions {
		if actions[i].Op != "fill" {
			continue
		}
		v, ok := byRef[actions[i].Ref]
		if !ok || len(v) == 0 {
			return errors.New("no approved value for the target element")
		}
		actions[i].Text = string(v)
	}
	return nil
}

// sameAppScope compares a bundle id with a bundle id or an app display name, allowing a trailing component match.
func sameAppScope(bundleID, target string) bool {
	a := strings.ToLower(strings.TrimSpace(bundleID))
	b := strings.ToLower(strings.TrimSpace(target))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}

// forwardSafeRelease asks the helper to post release events for keys/buttons the arbiter released. Best effort: the
// node-side state is already cleared, and a dead connection is dropped.
func (s *controlService) forwardSafeRelease(ctx context.Context, mods, buttons []string) {
	if len(mods) == 0 && len(buttons) == 0 {
		return
	}
	sess, err := s.session(ctx)
	if err != nil {
		s.dropSession()
		return
	}
	req := proto.PersonaControlRequest{
		Op:     "safe_release",
		Reason: "arbiter preemption",
	}
	req.Action = &proto.PersonaControlAction{Op: "release_keys", Modifiers: mods, Button: firstOrEmpty(buttons)}
	_, _, _ = sess.call(ctx, req)
}

func buttonsFor(act proto.PersonaControlAction) []string {
	if act.Button != "" {
		return []string{act.Button}
	}
	return nil
}

func firstOrEmpty(xs []string) string {
	if len(xs) > 0 {
		return xs[0]
	}
	return ""
}

func (s *controlService) decisionResult(op string, d arbiterDecision, tree *proto.PersonaControlTree) *proto.PersonaControlResult {
	return &proto.PersonaControlResult{
		OK:                d.Accepted,
		Op:                op,
		Code:              d.Code,
		LeaseEpoch:        d.LeaseEpoch,
		HumanEpoch:        d.HumanEpoch,
		ApprovalRevision:  d.ApprovalRevision,
		TreeRevision:      d.TreeRevision,
		SafeReleased:      d.SafeRelease,
		ReleasedModifiers: d.ReleasedMods,
		ReleasedButtons:   d.ReleasedButtons,
		QueueDepth:        d.QueueDepth,
		Tree:              tree,
	}
}

func (s *controlService) unavailableResult(op string, err error) *proto.PersonaControlResult {
	reason := err.Error()
	if errors.Is(err, errHostUnavailable) {
		reason = "persona control host is not wired"
	}
	return &proto.PersonaControlResult{OK: false, Op: op, Code: controlCodeUnavailable, Reason: reason}
}

// wireFailure maps an explicit helper refusal (ok=false) without counting any primitive as accepted.
func (s *controlService) wireFailure(op string, resp *controlWireResponse) *proto.PersonaControlResult {
	reason := "helper refused the control request"
	code := ""
	var epoch, human, approval, tree int64
	var mods, buttons []string
	var safe bool
	if resp != nil {
		if resp.Reason != "" {
			reason = resp.Reason
		}
		code = resp.Code
		epoch, human = resp.LeaseEpoch, resp.HumanEpoch
		approval, tree = resp.ApprovalRevision, resp.TreeRevision
		mods, buttons, safe = resp.ReleasedModifiers, resp.ReleasedButtons, resp.SafeReleased
	}
	return &proto.PersonaControlResult{
		OK:                false,
		Op:                op,
		Code:              code,
		Reason:            reason,
		LeaseEpoch:        epoch,
		HumanEpoch:        human,
		ApprovalRevision:  approval,
		TreeRevision:      tree,
		ReleasedModifiers: mods,
		ReleasedButtons:   buttons,
		SafeReleased:      safe,
	}
}

// wireResult maps a helper response and optional raw image into the result, reusing the shared frame tracker.
func (s *controlService) wireResult(op string, resp controlWireResponse, rawImg []byte, diff bool, session string, target controlTarget) *proto.PersonaControlResult {
	res := &proto.PersonaControlResult{
		OK:                resp.OK,
		Op:                op,
		Code:              resp.Code,
		Reason:            resp.Reason,
		Tree:              resp.Tree,
		LeaseEpoch:        resp.LeaseEpoch,
		HumanEpoch:        resp.HumanEpoch,
		ApprovalRevision:  resp.ApprovalRevision,
		TreeRevision:      resp.TreeRevision,
		ReleasedModifiers: resp.ReleasedModifiers,
		ReleasedButtons:   resp.ReleasedButtons,
		SafeReleased:      resp.SafeReleased,
	}
	if len(rawImg) > 0 {
		cr := &proto.ComputerResult{}
		scopes := []string{fmt.Sprintf("ctl:pid:%d:win:%d", target.PID, target.WindowID)}
		applyComputerScreenshot(cr, rawImg, session, scopes, diff, nil)
		res.Image = cr.Image
		res.Unchanged = cr.Unchanged
		res.DirtyRect = cr.DirtyRect
		res.FullWidth = cr.FullWidth
		res.FullHeight = cr.FullHeight
	}
	return res
}

// protectedAppName is the fail-closed node-side reuse of the same protected-app rules the hub gate uses.
func protectedAppName(app string, pid, windowID int) bool {
	_ = pid
	_ = windowID
	if app == "" {
		return false
	}
	if protectedapps.Is(app, app) {
		return true
	}
	return protectedapps.IsProtectedOrVaultApp(app, app)
}

// NativeCall is the computer.call entry for backend=persona_native. It parses the hub envelope and returns a
// ComputerResult carrying the JSON PersonaControlResult.
func NativeCall(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	var env struct {
		Session string                    `json:"session"`
		Tool    string                    `json:"tool"`
		Args    json.RawMessage           `json:"args"`
		Secrets *proto.ComputerSecretFill `json:"secrets"`
		Diff    bool                      `json:"diff"`
	}
	if err := json.Unmarshal(params, &env); err != nil {
		return nil, err
	}
	var req proto.PersonaControlRequest
	if len(env.Args) > 0 {
		if err := json.Unmarshal(env.Args, &req); err != nil {
			return nil, err
		}
	} else if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if req.Session == "" {
		req.Session = env.Session
	}
	if req.Op == "" && env.Tool != "" {
		req.Op = env.Tool
	}
	// A batch tool may pass the ControlBatch directly as args or inside {"batch": {...}}.
	if req.Op == "batch" && req.Batch == nil && len(env.Args) > 0 {
		var batch proto.ControlBatch
		if err := json.Unmarshal(env.Args, &batch); err == nil && len(batch.Steps) > 0 {
			req.Batch = &batch
		}
	}
	if env.Diff {
		req.Diff = true
	}
	res, err := controlSvc.ControlWithSecrets(ctx, req, env.Secrets)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(res)
	out := &proto.ComputerResult{Output: raw}
	if res.Image != nil {
		out.Image = res.Image
		out.Unchanged = res.Unchanged
		out.DirtyRect = res.DirtyRect
		out.FullWidth = res.FullWidth
		out.FullHeight = res.FullHeight
	}
	return out, nil
}
