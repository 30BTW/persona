package nodecua

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestArbiterSingleOwnerAndApproval(t *testing.T) {
	a := newArbiter()
	d1 := a.Acquire("agent-a", controlTarget{App: "com.example.app", PID: 10, WindowID: 1}, 3)
	if !d1.Accepted || d1.LeaseEpoch != 1 {
		t.Fatalf("first acquire = %+v", d1)
	}
	d2 := a.Acquire("agent-b", controlTarget{App: "com.example.app", PID: 10, WindowID: 1}, 3)
	if d2.Accepted || d2.Code != controlCodeLeaseBusy {
		t.Fatalf("second owner = %+v, want lease_busy", d2)
	}
	// Same owner with the same approval revision is an idempotent renew, not a second owner.
	d3 := a.Acquire("agent-a", controlTarget{App: "com.example.app", PID: 10, WindowID: 1}, 3)
	if !d3.Accepted || d3.LeaseEpoch != 1 {
		t.Fatalf("renew = %+v", d3)
	}
	if v := a.CheckInvariants(); len(v) != 0 {
		t.Fatalf("invariants violated: %v", v)
	}
}

func TestPreemptInvalidatesOldEpochAndReleases(t *testing.T) {
	a := newArbiter()
	d := a.Acquire("a", controlTarget{App: "x", PID: 1}, 1)
	epoch := d.LeaseEpoch
	if kd := a.KeyDown(epoch, "cmd"); !kd.Accepted {
		t.Fatalf("keydown: %+v", kd)
	}
	p := a.HumanPreempt()
	if p.HumanEpoch != 1 || !p.SafeRelease {
		t.Fatalf("preempt = %+v", p)
	}
	if len(p.ReleasedMods) != 1 || p.ReleasedMods[0] != "cmd" {
		t.Fatalf("release mods = %v", p.ReleasedMods)
	}
	if mods, buttons := a.Held(); len(mods) != 0 || len(buttons) != 0 {
		t.Fatalf("held after preempt: mods=%v buttons=%v", mods, buttons)
	}
	// Old epoch actions are refused.
	act := proto.PersonaControlAction{Op: "click", Ref: "e1"}
	bad := a.BeginAction(epoch, 1, 0, controlTarget{App: "x", PID: 1}, "x", 1, 0, act)
	if bad.Accepted || bad.Code != controlCodeStaleEpoch {
		t.Fatalf("old epoch action = %+v, want stale_lease_epoch", bad)
	}
	// A new epoch cannot reuse the old approval revision without a fresh acquire.
	if _, ok, _ := a.Dequeue(); ok {
		t.Fatal("queue must be empty after preempt")
	}
}

func TestPhysicalHoldIsNotReleasedByAgent(t *testing.T) {
	a := newArbiter()
	a.Acquire("a", controlTarget{App: "x"}, 1)
	a.KeyDown(1, "shift")
	// The human physically holds cmd while the agent also held shift.
	a.HumanKeyDown("cmd")
	p := a.HumanPreempt()
	for _, m := range p.ReleasedMods {
		if m == "cmd" {
			t.Fatalf("agent must not release a physically held modifier: %v", p.ReleasedMods)
		}
	}
	if len(p.ReleasedMods) != 1 || p.ReleasedMods[0] != "shift" {
		t.Fatalf("expected only shift released, got %v", p.ReleasedMods)
	}
}

func TestCloseAndCrashReleaseEverything(t *testing.T) {
	for _, op := range []string{"close", "crash"} {
		a := newArbiter()
		d := a.Acquire("a", controlTarget{App: "x"}, 1)
		a.ButtonDown(d.LeaseEpoch, "left")
		var out arbiterDecision
		if op == "close" {
			out = a.Close(d.LeaseEpoch)
		} else {
			out = a.Crash()
		}
		if !out.SafeRelease || len(out.ReleasedButtons) != 1 {
			t.Fatalf("%s release = %+v", op, out)
		}
		if mods, buttons := a.Held(); len(mods) != 0 || len(buttons) != 0 {
			t.Fatalf("%s held leftovers: %v %v", op, mods, buttons)
		}
		if v := a.CheckInvariants(); len(v) != 0 {
			t.Fatalf("%s invariants: %v", op, v)
		}
	}
}

func TestReleaseAndCloseReportAccepted(t *testing.T) {
	for _, op := range []string{"release", "close"} {
		a := newArbiter()
		lease := a.Acquire("a", controlTarget{App: "x"}, 1)
		var d arbiterDecision
		if op == "close" {
			d = a.Close(lease.LeaseEpoch)
		} else {
			d = a.Release(lease.LeaseEpoch)
		}
		if !d.Accepted || d.Code != "" {
			t.Fatalf("%s = %+v, want Accepted true and empty code", op, d)
		}
	}
	// A stale epoch still force-releases input but the rejection must remain visible.
	a := newArbiter()
	a.Acquire("a", controlTarget{App: "x"}, 1)
	d := a.Release(999)
	if d.Accepted || d.Code != controlCodeStaleEpoch {
		t.Fatalf("stale release = %+v, want accepted=false %s", d, controlCodeStaleEpoch)
	}
}

func TestReleaseOpsReportOKThroughClient(t *testing.T) {
	for _, op := range []string{"release", "release_lease", "close"} {
		t.Run(op, func(t *testing.T) {
			h, client := serveFakeHelper(t)
			old := currentControlDialer()
			SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) { return client, nil }))
			t.Cleanup(func() { SetControlDialer(old) })
			svc := newControlService()
			svc.protectedTarget = func(string, int, int) bool { return false }
			if lease, err := svc.Control(context.Background(), proto.PersonaControlRequest{
				Op: "open_lease", Session: "s", App: "com.example.app", ApprovalRevision: 1,
			}); err != nil || !lease.OK {
				t.Fatalf("lease = %+v err=%v", lease, err)
			}
			res, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: op, LeaseEpoch: 1})
			if err != nil {
				t.Fatalf("%s transport error: %v", op, err)
			}
			if !res.OK || res.Code != "" {
				t.Fatalf("%s = %+v, want OK true empty code", op, res)
			}
			if len(h.seen) == 0 || h.seen[len(h.seen)-1].Op != op {
				t.Fatalf("helper did not receive %s: %+v", op, h.seen)
			}
		})
	}
}

func TestReleaseStaleEpochReportsFailureThroughClient(t *testing.T) {
	_, client := serveFakeHelper(t)
	old := currentControlDialer()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) { return client, nil }))
	t.Cleanup(func() { SetControlDialer(old) })
	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }
	if lease, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", Session: "s", App: "com.example.app", ApprovalRevision: 1,
	}); err != nil || !lease.OK {
		t.Fatalf("lease = %+v err=%v", lease, err)
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "release", LeaseEpoch: 999})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res.OK || res.Code != controlCodeStaleEpoch {
		t.Fatalf("stale release = %+v, want OK false %s", res, controlCodeStaleEpoch)
	}
}

func TestApprovalAndTreeAndTargetRevisions(t *testing.T) {
	a := newArbiter()
	d := a.Acquire("a", controlTarget{App: "com.example.app", PID: 7, WindowID: 9}, 5)
	a.SetTreeRevision(12)
	base := proto.PersonaControlAction{Op: "click", Ref: "e1"}

	if bad := a.BeginAction(d.LeaseEpoch, 4, 12, controlTarget{}, "com.example.app", 7, 9, base); bad.Code != controlCodeApprovalStale {
		t.Fatalf("approval mismatch code = %q", bad.Code)
	}
	if bad := a.BeginAction(d.LeaseEpoch, 5, 99, controlTarget{}, "com.example.app", 7, 9, base); bad.Code != controlCodeTreeStale {
		t.Fatalf("tree mismatch code = %q", bad.Code)
	}
	if bad := a.BeginAction(d.LeaseEpoch, 5, 12, controlTarget{}, "com.other", 7, 9, base); bad.Code != controlCodeTargetMismatch {
		t.Fatalf("target mismatch code = %q", bad.Code)
	}
	if ok := a.BeginAction(d.LeaseEpoch, 5, 12, controlTarget{}, "com.example.app", 7, 9, base); !ok.Accepted {
		t.Fatalf("valid action refused: %+v", ok)
	}
}

func TestProtectedAppNeverGetsLease(t *testing.T) {
	a := newArbiter()
	a.SetProtected(true)
	d := a.Acquire("a", controlTarget{App: "System Settings"}, 1)
	if d.Accepted || d.Code != controlCodeProtected {
		t.Fatalf("protected acquire = %+v", d)
	}
	if v := a.CheckInvariants(); len(v) != 0 {
		t.Fatalf("protected invariants: %v", v)
	}
}

// TestRefuseOpenLeaseOwnerIsolation mirrors the helper-side open_lease refusal: a same-owner refusal revokes the
// live lease and reports held input for safe release; a different-owner refusal preserves the owner's lease and
// held input; a refusal with no lease releases nothing.
func TestRefuseOpenLeaseOwnerIsolation(t *testing.T) {
	target := controlTarget{App: "com.example.app", PID: 10, WindowID: 1}
	for _, code := range []string{controlCodeTargetNotFound, controlCodeAmbiguousTarget} {
		// Same owner: revoke, cancel the queue and return held input for HID release.
		a := newArbiter()
		a.Acquire("session-a", target, 1)
		a.KeyDown(1, "cmd")
		a.ButtonDown(1, "left")
		d := a.RefuseOpenLease("session-a", code)
		if d.Accepted || d.Code != code || !d.SafeRelease {
			t.Fatalf("%s same-owner refusal = %+v", code, d)
		}
		if len(d.ReleasedMods) != 1 || d.ReleasedMods[0] != "cmd" ||
			len(d.ReleasedButtons) != 1 || d.ReleasedButtons[0] != "left" {
			t.Fatalf("%s same-owner refusal released mods=%v buttons=%v", code, d.ReleasedMods, d.ReleasedButtons)
		}
		if status, epoch, _, _, _ := a.Status(); status == controlStatusLeased || epoch != 0 {
			t.Fatalf("%s same-owner refusal kept lease status=%q epoch=%d", code, status, epoch)
		}
		if mods, buttons := a.Held(); len(mods) != 0 || len(buttons) != 0 {
			t.Fatalf("%s same-owner refusal kept held input mods=%v buttons=%v", code, mods, buttons)
		}
		if bad := a.CheckInvariants(); len(bad) != 0 {
			t.Fatalf("%s same-owner refusal invariants: %v", code, bad)
		}

		// Different owner: preserve the live lease, held input and queued request without a release.
		a = newArbiter()
		lease := a.Acquire("session-a", target, 1)
		a.KeyDown(lease.LeaseEpoch, "cmd")
		a.ButtonDown(lease.LeaseEpoch, "left")
		queued := proto.PersonaControlAction{Op: "click", Ref: "e1"}
		if enq := a.Enqueue(lease.LeaseEpoch, 1, 0, queued); !enq.Accepted {
			t.Fatalf("%s enqueue before different-owner refusal = %+v", code, enq)
		}
		d = a.RefuseOpenLease("session-b", code)
		if d.Accepted || d.Code != code || d.SafeRelease || len(d.ReleasedMods) != 0 || len(d.ReleasedButtons) != 0 {
			t.Fatalf("%s different-owner refusal = %+v", code, d)
		}
		if _, epoch, _, _, _ := a.Status(); epoch != lease.LeaseEpoch {
			t.Fatalf("%s different-owner refusal changed epoch=%d want %d", code, epoch, lease.LeaseEpoch)
		}
		if len(a.queue) != 1 || a.queueCanceled {
			t.Fatalf("%s different-owner refusal changed queue len=%d canceled=%v", code, len(a.queue), a.queueCanceled)
		}
		if mods, buttons := a.Held(); len(mods) != 1 || mods[0] != "cmd" ||
			len(buttons) != 1 || buttons[0] != "left" {
			t.Fatalf("%s different-owner refusal changed held input mods=%v buttons=%v", code, mods, buttons)
		}
		if item, ok, decision := a.Dequeue(); !ok || item.action.Op != queued.Op || item.action.Ref != queued.Ref {
			t.Fatalf("%s different-owner refusal queue replay = ok=%v decision=%+v", code, ok, decision)
		}
		if bad := a.CheckInvariants(); len(bad) != 0 {
			t.Fatalf("%s different-owner refusal invariants: %v", code, bad)
		}
	}

	// No live lease: nothing to revoke or release.
	a := newArbiter()
	d := a.RefuseOpenLease("session-a", controlCodeTargetNotFound)
	if d.Accepted || d.SafeRelease || len(d.ReleasedMods) != 0 || len(d.ReleasedButtons) != 0 {
		t.Fatalf("no-lease refusal = %+v", d)
	}

	// Unsupported refusal codes are invalid requests and never clear the protected flag or a live lease.
	a = newArbiter()
	a.SetProtected(true)
	if d = a.RefuseOpenLease("session-a", controlCodeProtected); d.Code != controlCodeInvalidRequest || !a.protectedTarget {
		t.Fatalf("protected-code refusal = %+v protected=%v", d, a.protectedTarget)
	}
}

func TestReconnectDoesNotRestoreLease(t *testing.T) {
	a := newArbiter()
	d := a.Acquire("a", controlTarget{App: "x"}, 1)
	r := a.Reconnect(d.LeaseEpoch)
	if r.Code != controlCodeStaleEpoch {
		t.Fatalf("reconnect = %+v, want stale", r)
	}
	if _, ok, _ := a.Dequeue(); ok {
		t.Fatal("queue replay after reconnect")
	}
	// The old epoch cannot act; a fresh lease requires a new approval.
	if bad := a.BeginAction(d.LeaseEpoch, 1, 0, controlTarget{App: "x"}, "x", 0, 0,
		proto.PersonaControlAction{Op: "press", Key: "return"}); bad.Code != controlCodeStaleEpoch {
		t.Fatalf("old epoch action after reconnect = %q", bad.Code)
	}
	fresh := a.Acquire("a", controlTarget{App: "x"}, 2)
	if !fresh.Accepted || fresh.LeaseEpoch == d.LeaseEpoch {
		t.Fatalf("fresh acquire = %+v", fresh)
	}
}

func TestBoundedQueueCancelNoReplay(t *testing.T) {
	a := newArbiter()
	d := a.Acquire("a", controlTarget{App: "x"}, 1)
	act := proto.PersonaControlAction{Op: "click"}
	for i := 0; i < controlQueueCapacity; i++ {
		if e := a.Enqueue(d.LeaseEpoch, 1, 0, act); !e.Accepted {
			t.Fatalf("enqueue %d: %+v", i, e)
		}
	}
	full := a.Enqueue(d.LeaseEpoch, 1, 0, act)
	if full.Code != controlCodeQueueFull {
		t.Fatalf("capacity code = %q", full.Code)
	}
	a.CancelQueue(d.LeaseEpoch)
	if _, ok, _ := a.Dequeue(); ok {
		t.Fatal("canceled queue replayed an action")
	}
	if e := a.Enqueue(d.LeaseEpoch, 1, 0, act); e.Code != controlCodeCanceled {
		t.Fatalf("enqueue after cancel = %q", e.Code)
	}
	// A new lease clears the canceled flag.
	a.Release(d.LeaseEpoch)
	d2 := a.Acquire("a", controlTarget{App: "x"}, 2)
	if e := a.Enqueue(d2.LeaseEpoch, 2, 0, act); !e.Accepted {
		t.Fatalf("enqueue after new lease: %+v", e)
	}
}

func TestProtectedNameClassification(t *testing.T) {
	if !protectedAppName("com.apple.SystemPreferences", 0, 0) && !protectedAppName("System Settings", 0, 0) {
		t.Fatal("System Settings should be protected")
	}
	if protectedAppName("com.example.texteditor", 0, 0) {
		t.Fatal("ordinary app should not be protected")
	}
}

// fakeHelper is a minimal server side of the control JSON protocol over net.Pipe. It speaks the same envelope
// (type/id + result) as the Swift ControlServer and can reject selected ops or close the connection.
type fakeHelper struct {
	conn net.Conn
	mu   sync.Mutex
	seen []proto.PersonaControlRequest
	raw  []string
	// reject maps an op to a refusal code; the response is ok:false with that code.
	reject map[string]string
	// closeOnOp closes the connection before replying to that op (deterministic disconnect).
	closeOnOp string
	count     int
}

func serveFakeHelper(t *testing.T) (*fakeHelper, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	h := &fakeHelper{conn: server, reject: map[string]string{}}
	go func() {
		_ = json.NewEncoder(server).Encode(controlHello{Type: "hello", ProtocolVersion: controlProtocolVersion, Accessibility: "granted"})
		sc := bufio.NewScanner(server)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			line := sc.Bytes()
			var req controlWireRequest
			if err := json.Unmarshal(line, &req); err != nil {
				return
			}
			h.mu.Lock()
			h.seen = append(h.seen, req.PersonaControlRequest)
			h.raw = append(h.raw, string(line))
			h.count++
			code, rejected := h.reject[req.Op]
			if !rejected && req.Action != nil {
				code, rejected = h.reject[req.Action.Op]
			}
			closeOnOp := h.closeOnOp
			h.mu.Unlock()
			if closeOnOp != "" && req.Op == closeOnOp {
				_ = server.Close()
				return
			}

			result := proto.PersonaControlResult{OK: true, Op: req.Op, Tree: &proto.PersonaControlTree{Revision: 1, RootRef: "root"}}
			if rejected {
				result.OK = false
				result.Code = code
				result.Reason = "helper refused"
			}
			resp := controlWireResponse{Type: "result", ID: req.ID, PersonaControlResult: result}
			_ = json.NewEncoder(server).Encode(resp)
		}
	}()
	return h, client
}

type controlDialerFunc func(context.Context) (net.Conn, error)

func (f controlDialerFunc) DialControl(ctx context.Context) (net.Conn, error) { return f(ctx) }

func TestControlServiceOverPipe(t *testing.T) {
	h, client := serveFakeHelper(t)
	old := currentControlDialer()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) { return client, nil }))
	t.Cleanup(func() { SetControlDialer(old) })

	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }

	lease, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", Session: "s", App: "com.example.app", ApprovalRevision: 1,
	})
	if err != nil || !lease.OK || lease.LeaseEpoch != 1 {
		t.Fatalf("lease = %+v err=%v", lease, err)
	}
	act, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", LeaseEpoch: 1, ApprovalRevision: 1, App: "com.example.app",
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "cmd", Modifiers: []string{"cmd"}},
	})
	if err != nil || !act.OK {
		t.Fatalf("key down = %+v err=%v", act, err)
	}
	preempt, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "preempt"})
	if err != nil || !preempt.SafeReleased || len(preempt.ReleasedModifiers) != 1 {
		t.Fatalf("preempt = %+v err=%v", preempt, err)
	}
	// The lease lifecycle (open_lease, act, preempt) was forwarded to the helper.
	ops := map[string]bool{}
	for _, seen := range h.seen {
		ops[seen.Op] = true
	}
	for _, want := range []string{"open_lease", "act", "preempt"} {
		if !ops[want] {
			t.Fatalf("helper did not receive %s; seen=%+v", want, h.seen)
		}
	}
	// Old epoch is rejected before any further helper write.
	bad, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", LeaseEpoch: 1, ApprovalRevision: 1, App: "com.example.app",
		Action: &proto.PersonaControlAction{Op: "click"},
	})
	if err != nil || bad.OK || bad.Code != controlCodeStaleEpoch {
		t.Fatalf("stale act = %+v err=%v", bad, err)
	}
}

// TestHelperRefusalIsNotCountedAsAccepted covers P0-2: when the helper rejects a write (e.g. stale epoch after a
// human preempt), Go must abort, report failure and never increment accepted.
func TestHelperRefusalIsNotCountedAsAccepted(t *testing.T) {
	h, client := serveFakeHelper(t)
	h.reject["act"] = controlCodeStaleEpoch
	old := currentControlDialer()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) { return client, nil }))
	t.Cleanup(func() { SetControlDialer(old) })

	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }
	if lease, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", Session: "s", App: "app", ApprovalRevision: 1,
	}); err != nil || !lease.OK {
		t.Fatalf("lease %+v err=%v", lease, err)
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", LeaseEpoch: 1, ApprovalRevision: 1, App: "app",
		Action: &proto.PersonaControlAction{Op: "click"},
	})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res.OK || res.Code != controlCodeStaleEpoch {
		t.Fatalf("want helper stale refusal, got %+v", res)
	}
	if res.Accepted != 0 {
		t.Fatalf("rejected action counted accepted=%d", res.Accepted)
	}
}

// TestHelperDisconnectFencesLease covers P1-8: a dropped helper connection closes the epoch and a delayed old-epoch
// write is refused without replay.
func TestHelperDisconnectFencesLease(t *testing.T) {
	h, client := serveFakeHelper(t)
	h.closeOnOp = "act"
	old := currentControlDialer()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) { return client, nil }))
	t.Cleanup(func() { SetControlDialer(old) })

	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }
	if _, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", Session: "s", App: "app", ApprovalRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// The helper closes before answering the first write: the call yields an unavailable result (the service
	// surfaces transport failures in the result, not as a Go error), and the session is dropped/fenced.
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", LeaseEpoch: 1, ApprovalRevision: 1, App: "app",
		Action: &proto.PersonaControlAction{Op: "click"},
	})
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if res == nil || res.OK || res.Code != controlCodeUnavailable {
		t.Fatalf("expected unavailable result after disconnect, got %+v", res)
	}
	// The dropped session fenced the epoch; a delayed old-epoch write cannot succeed.
	bad, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", LeaseEpoch: 1, ApprovalRevision: 1, App: "app",
		Action: &proto.PersonaControlAction{Op: "click"},
	})
	if err == nil && bad.OK {
		t.Fatalf("old epoch write succeeded after disconnect: %+v", bad)
	}
}

// TestWireEnvelopeEchoesIDAndType is the real loopback codec test for P0-1: a request encoded with the production
// envelope is decoded by the same shape the Swift helper uses, and the response must echo id/type.
func TestWireEnvelopeEchoesIDAndType(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	go func() {
		_ = json.NewEncoder(server).Encode(controlHello{Type: "hello", ProtocolVersion: controlProtocolVersion})
		sc := bufio.NewScanner(server)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var req controlWireRequest
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				return
			}
			_ = json.NewEncoder(server).Encode(controlWireResponse{
				Type: "result", ID: req.ID,
				PersonaControlResult: proto.PersonaControlResult{OK: true, Op: req.Op},
			})
		}
	}()
	sess := newControlSession(client)
	if err := sess.handshake(); err != nil {
		t.Fatal(err)
	}
	resp, _, err := sess.call(context.Background(), proto.PersonaControlRequest{Op: "status"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.ID == 0 || resp.Type != "result" {
		t.Fatalf("envelope not correlated: id=%d type=%q", resp.ID, resp.Type)
	}
}

func TestButtonDownAliasTracksAndStaleButtonUpIsFenced(t *testing.T) {
	a := newArbiter()
	d := a.Acquire("a", controlTarget{App: "app"}, 1)
	begin := a.BeginAction(d.LeaseEpoch, 1, 0, controlTarget{App: "app"}, "app", 0, 0,
		proto.PersonaControlAction{Op: "mouse_down", Button: "left"})
	if !begin.Accepted {
		t.Fatalf("mouse_down alias not accepted: %+v", begin)
	}
	if _, buttons := a.Held(); len(buttons) != 1 {
		t.Fatalf("button not tracked: %v", buttons)
	}
	up := a.ButtonUp(d.LeaseEpoch+1, "left")
	if up.Code != controlCodeStaleEpoch {
		t.Fatalf("stale button up code = %q", up.Code)
	}
	ok := a.ButtonUp(d.LeaseEpoch, "left")
	if !ok.Accepted {
		t.Fatalf("matching button up rejected: %+v", ok)
	}
}

func TestControlServiceUnavailableWithoutDialer(t *testing.T) {
	old := currentControlDialer()
	SetControlDialer(nil)
	t.Cleanup(func() { SetControlDialer(old) })
	svc := newControlService()
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree"})
	if err != nil || res.OK || res.Code != controlCodeUnavailable {
		t.Fatalf("unavailable = %+v err=%v", res, err)
	}
}

func TestResolveControlSecretsByRef(t *testing.T) {
	old := fillTaker
	consumed := false
	fillTaker = func(ticket string) [][]byte {
		if ticket != "ticket-1" || consumed {
			return nil
		}
		consumed = true
		return [][]byte{[]byte("s3cret")}
	}
	t.Cleanup(func() { fillTaker = old })
	sec := &proto.ComputerSecretFill{
		Ticket: "ticket-1",
		Items:  []proto.BrowserSecretItem{{Ref: "e-password"}},
	}
	actions := []proto.PersonaControlAction{{Op: "fill", Ref: "e-password"}}
	if err := resolveControlSecrets(sec, actions, ""); err != nil {
		t.Fatal(err)
	}
	if actions[0].Text != "s3cret" {
		t.Fatalf("value not bound: %q", actions[0].Text)
	}
	if err := resolveControlSecrets(sec, actions, ""); err == nil {
		t.Fatal("ticket must be single-use")
	}
}

func TestResolveControlSecretsRejectsAppMismatchBeforeConsume(t *testing.T) {
	consumed := false
	old := fillTaker
	fillTaker = func(string) [][]byte { consumed = true; return [][]byte{[]byte("x")} }
	t.Cleanup(func() { fillTaker = old })
	sec := &proto.ComputerSecretFill{
		Ticket: "ticket-app",
		App:    "com.example.vault",
		Items:  []proto.BrowserSecretItem{{Ref: "e-password"}},
	}
	actions := []proto.PersonaControlAction{{Op: "fill", Ref: "e-password"}}
	err := resolveControlSecrets(sec, actions, "com.other.app")
	if err == nil {
		t.Fatal("expected app scope mismatch")
	}
	if consumed {
		t.Fatal("ticket must not be consumed when scope validation fails")
	}
}

// restartableHelper models a helper process that restarts with its epoch counter reset while the node keeps a
// monotonic epoch. Each dial is a fresh net.Pipe/server state.
type restartableHelper struct {
	mu     sync.Mutex
	epoch  int64
	accept bool
}

func (h *restartableHelper) serve(t *testing.T, server net.Conn) {
	t.Helper()
	_ = json.NewEncoder(server).Encode(controlHello{Type: "hello", ProtocolVersion: controlProtocolVersion})
	sc := bufio.NewScanner(server)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var req controlWireRequest
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		h.mu.Lock()
		epoch := h.epoch
		if req.Op == "open_lease" {
			// Mirror Swift: max(next, minEpoch-1)+1, never below the node's lower bound.
			floor := req.MinEpoch - 1
			if floor < 0 {
				floor = 0
			}
			if epoch < floor {
				epoch = floor
			}
			epoch++
			h.epoch = epoch
		}
		h.mu.Unlock()
		resp := controlWireResponse{Type: "result", ID: req.ID, PersonaControlResult: proto.PersonaControlResult{
			OK: true, Op: req.Op, LeaseEpoch: epoch,
		}}
		_ = json.NewEncoder(server).Encode(resp)
	}
}

func TestHelperRestartAlignsEpochViaMinEpoch(t *testing.T) {
	old := currentControlDialer()
	h := &restartableHelper{}
	SetControlDialer(controlDialerFunc(func(ctx context.Context) (net.Conn, error) {
		server, client := net.Pipe()
		go h.serve(t, server)
		return client, nil
	}))
	t.Cleanup(func() { SetControlDialer(old) })

	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }
	lease, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", Session: "s", App: "app", ApprovalRevision: 1,
	})
	if err != nil || !lease.OK || lease.LeaseEpoch != 1 {
		t.Fatalf("first lease %+v err=%v", lease, err)
	}
	if _, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", ApprovalRevision: 1, App: "app",
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "cmd", Modifiers: []string{"cmd"}},
	}); err != nil {
		t.Fatalf("first act: %v", err)
	}

	// Simulate helper restart: drop the session; the next dial is a brand-new helper with epoch reset.
	svc.dropSession()

	lease2, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", Session: "s", App: "app", ApprovalRevision: 1,
	})
	if err != nil || !lease2.OK {
		t.Fatalf("reopen after restart %+v err=%v", lease2, err)
	}
	if lease2.LeaseEpoch != 2 {
		t.Fatalf("epoch after restart = %d, want 2", lease2.LeaseEpoch)
	}
	if _, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", App: "app",
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "shift", Modifiers: []string{"shift"}},
	}); err != nil {
		t.Fatalf("act after restart: %v", err)
	}
	// The pre-restart epoch must be refused.
	bad, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", LeaseEpoch: 1, ApprovalRevision: 1, App: "app",
		Action: &proto.PersonaControlAction{Op: "click"},
	})
	if err != nil || bad.OK || bad.Code != controlCodeStaleEpoch {
		t.Fatalf("old epoch accepted after restart: %+v err=%v", bad, err)
	}
}

func TestHoldRolledBackWhenHelperRejectsDown(t *testing.T) {
	h, client := serveFakeHelper(t)
	h.reject["key_down"] = controlCodeStaleEpoch
	old := currentControlDialer()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) { return client, nil }))
	t.Cleanup(func() { SetControlDialer(old) })
	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }
	if _, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", App: "app", ApprovalRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "act", App: "app",
		Action: &proto.PersonaControlAction{Op: "key_down", Key: "cmd", Modifiers: []string{"cmd"}},
	})
	if err != nil || res.OK || res.Code != controlCodeStaleEpoch {
		t.Fatalf("want refusal, got %+v err=%v", res, err)
	}
	mods, buttons := svc.arbiter.Held()
	if len(mods) != 0 || len(buttons) != 0 {
		t.Fatalf("optimistic hold not rolled back: mods=%v buttons=%v", mods, buttons)
	}
}

func TestTreeReadProtectedDefenseInDepth(t *testing.T) {
	old := currentControlDialer()
	SetControlDialer(nil) // no helper: protection must be decided before any dial
	t.Cleanup(func() { SetControlDialer(old) })

	svc := newControlService()
	svc.protectedTarget = func(app string, _, _ int) bool { return app == "System Settings" }
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "tree", App: "System Settings",
	})
	if err != nil || res.OK || res.Code != controlCodeProtected {
		t.Fatalf("protected tree = %+v err=%v", res, err)
	}

	// pid-only target with no resolver fails closed rather than reading an unverified app.
	svc2 := newControlService()
	svc2.resolveAppByPID = nil
	res2, err := svc2.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", PID: 4242})
	if err != nil || res2.OK || res2.Code != controlCodeProtected {
		t.Fatalf("pid-only unresolved tree = %+v err=%v", res2, err)
	}

	// An injected resolver that identifies a protected bundle is also refused.
	svc3 := newControlService()
	svc3.resolveAppByPID = func(int) (string, string) { return "System Settings", "com.apple.systempreferences" }
	svc3.protectedTarget = protectedAppName
	res3, err := svc3.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", PID: 4242})
	if err != nil || res3.OK || res3.Code != controlCodeProtected {
		t.Fatalf("resolved protected tree = %+v err=%v", res3, err)
	}
}

func TestTreeHelperRefusalIsNotWrappedAsSuccess(t *testing.T) {
	h, client := serveFakeHelper(t)
	h.reject["tree"] = controlCodeProtected
	old := currentControlDialer()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) { return client, nil }))
	t.Cleanup(func() { SetControlDialer(old) })

	svc := newControlService()
	// app empty and pid 0: the node-side pre-check cannot know the frontmost app, so the helper refusal is
	// the authoritative result and must surface as failure rather than an empty successful tree.
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Code != controlCodeProtected {
		t.Fatalf("tree refusal wrapped as success: %+v", res)
	}
	if res.Tree != nil {
		t.Fatalf("failed tree response must not carry a tree: %+v", res.Tree)
	}
}

func TestAcquireClearsStaleQueueOnNewEpoch(t *testing.T) {
	a := newArbiter()
	d := a.Acquire("a", controlTarget{App: "app"}, 1)
	act := proto.PersonaControlAction{Op: "click"}
	for i := 0; i < controlQueueCapacity; i++ {
		if e := a.Enqueue(d.LeaseEpoch, 1, 0, act); !e.Accepted {
			t.Fatalf("enqueue %d: %+v", i, e)
		}
	}
	if e := a.Enqueue(d.LeaseEpoch, 1, 0, act); e.Code != controlCodeQueueFull {
		t.Fatalf("expected queue full, got %+v", e)
	}
	renewed := a.Acquire("a", controlTarget{App: "app"}, 2)
	if !renewed.Accepted || renewed.LeaseEpoch != d.LeaseEpoch+1 {
		t.Fatalf("reapproval = %+v", renewed)
	}
	after := a.Enqueue(renewed.LeaseEpoch, 2, 0, act)
	if !after.Accepted || after.QueueDepth != 1 {
		t.Fatalf("queue not cleared on new lease: %+v", after)
	}
}
