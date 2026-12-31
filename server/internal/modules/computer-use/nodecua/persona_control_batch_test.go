package nodecua

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// batchFakeHelper is a configurable control helper over net.Pipe: it serves a semantic tree and can refuse selected
// tree or act calls by stable code. blockActRemaining counts act calls that hang until the client closes the
// connection (the node's step deadline), modeling an unresponsive helper.
type batchFakeHelper struct {
	mu                sync.Mutex
	seen              []proto.PersonaControlRequest
	tree              *proto.PersonaControlTree
	treeCode          string
	actCodes          []string
	actCalls          int
	blockActRemaining int
}

func (h *batchFakeHelper) serve(conn net.Conn) {
	_ = json.NewEncoder(conn).Encode(controlHello{Type: "hello", ProtocolVersion: controlProtocolVersion, Accessibility: "granted"})
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var req controlWireRequest
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		h.mu.Lock()
		h.seen = append(h.seen, req.PersonaControlRequest)
		result := proto.PersonaControlResult{OK: true, Op: req.Op}
		switch req.Op {
		case "open_lease":
			if req.MinEpoch > 0 {
				result.LeaseEpoch = req.MinEpoch
			} else {
				result.LeaseEpoch = 1
			}
		case "tree":
			if h.treeCode != "" {
				result.OK = false
				result.Code = h.treeCode
				result.Reason = "helper tree refusal"
			} else {
				result.Tree = h.tree
			}
		case "act":
			h.actCalls++
			code := ""
			if len(h.actCodes) > 0 {
				code = h.actCodes[0]
				h.actCodes = h.actCodes[1:]
			}
			if code == "" && h.blockActRemaining > 0 {
				h.blockActRemaining--
				h.mu.Unlock()
				// Hold the response until the node deadline closes the connection; the watcher read detects that
				// close without consuming another request (the scanner is blocked on the same pipe read).
				closed := make(chan struct{})
				go func() {
					buf := make([]byte, 1)
					_, _ = conn.Read(buf)
					close(closed)
				}()
				select {
				case <-closed:
				case <-time.After(30 * time.Second):
				}
				return
			}
			if code != "" {
				result.OK = false
				result.Code = code
				result.Reason = "helper act refusal"
			}
		}
		h.mu.Unlock()
		_ = json.NewEncoder(conn).Encode(controlWireResponse{Type: "result", ID: req.ID, PersonaControlResult: result})
	}
}

func batchTestTree() *proto.PersonaControlTree {
	return &proto.PersonaControlTree{
		App: "TextEdit", PID: 42, WindowID: 4242, Revision: 7, RootRef: "e:1",
		Elements: []proto.PersonaControlElement{
			{Ref: "e:1", Role: "AXButton", Title: "Save", Enabled: true},
			{Ref: "e:2", Role: "AXTextField", Title: "Name", Enabled: true, Focused: true},
		},
	}
}

func newBatchTestService(t *testing.T, h *batchFakeHelper) *controlService {
	t.Helper()
	old := currentControlDialer()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) {
		server, client := net.Pipe()
		go h.serve(server)
		return client, nil
	}))
	t.Cleanup(func() { SetControlDialer(old) })
	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return false }
	return svc
}

func openBatchLease(t *testing.T, svc *controlService, app string, approval int64) {
	t.Helper()
	lease, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "open_lease", Session: "s", App: app, ApprovalRevision: approval,
	})
	if err != nil || !lease.OK {
		t.Fatalf("open_lease = %+v err=%v", lease, err)
	}
	tree, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", Session: "s", App: app})
	if err != nil || !tree.OK || tree.Tree == nil {
		t.Fatalf("tree = %+v err=%v", tree, err)
	}
}

func TestControlBatchTypedStepsAndReceipt(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "save", Query: "Save", Role: "AXButton", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "$save"}},
			{Kind: proto.ControlBatchKindWait, Condition: "element_exists", Ref: "$save", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAssert, Assertion: "title_equals", Expected: "Save", Ref: "e:1"},
			{Kind: proto.ControlBatchKindRecover, TimeoutMS: 500, Fallback: &proto.ControlBatchStep{
				Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "press", Key: "escape"},
			}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	})
	if err != nil || !res.OK || res.Batch == nil {
		t.Fatalf("batch = %+v err=%v", res, err)
	}
	r := res.Batch
	if !r.OK || r.Halted || r.Executed != 4 || len(r.Steps) != 5 {
		t.Fatalf("receipt = %+v", r)
	}
	wantStatus := []proto.ControlBatchStepStatus{
		proto.ControlBatchStatusOK, proto.ControlBatchStatusOK, proto.ControlBatchStatusOK,
		proto.ControlBatchStatusOK, proto.ControlBatchStatusSkipped,
	}
	for i, step := range r.Steps {
		if step.Index != i || step.Status != wantStatus[i] {
			t.Fatalf("step %d = %+v, want status %s", i, step, wantStatus[i])
		}
		if step.LeaseEpoch != 1 || step.TreeRevision != 7 {
			t.Fatalf("step %d missing revision binding: %+v", i, step)
		}
	}
	if r.Steps[0].ResolvedRef != "e:1" || r.Steps[4].Code != "recover_not_needed" {
		t.Fatalf("find/recover receipts = %+v %+v", r.Steps[0], r.Steps[4])
	}
	if r.ApprovalRevision != 1 || r.LeaseEpoch != 1 || r.TreeRevision != 7 {
		t.Fatalf("receipt revisions = %+v", r)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.actCalls != 1 {
		t.Fatalf("act calls = %d, want 1", h.actCalls)
	}
	for _, seen := range h.seen {
		if seen.Op == "act" && (seen.Action == nil || seen.Action.Ref != "e:1") {
			t.Fatalf("bound find ref not applied to act: %+v", seen.Action)
		}
	}
}

func TestControlBatchRecoverRunsOnceOnFailure(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree(), actCodes: []string{"element_unavailable"}}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
			{Kind: proto.ControlBatchKindRecover, TimeoutMS: 500, Fallback: &proto.ControlBatchStep{
				Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "press", Key: "escape"},
			}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
	})
	if err != nil || !res.OK || res.Batch == nil {
		t.Fatalf("batch with recover = %+v err=%v", res, err)
	}
	if res.Batch.Executed != 2 || len(res.Batch.Steps) != 2 {
		t.Fatalf("receipt = %+v", res.Batch)
	}
	if res.Batch.Steps[0].Status != "failed" || res.Batch.Steps[0].Code != "element_unavailable" {
		t.Fatalf("failed step = %+v", res.Batch.Steps[0])
	}
	if res.Batch.Steps[1].Status != "ok" || !res.Batch.Steps[1].RecoverUsed {
		t.Fatalf("recover step = %+v", res.Batch.Steps[1])
	}
}

func TestControlBatchRecoverTimeoutBoundsFallback(t *testing.T) {
	// The batch budget is deliberately large: a fallback that omits its own timeout must be cut off by the recover
	// step's timeout_ms, not allowed to consume the whole remaining batch budget.
	cases := []struct {
		name              string
		recoverTimeoutMS  int
		fallbackTimeoutMS int
		wantUpperMS       int64
	}{
		{name: "recover timeout caps an unset fallback timeout", recoverTimeoutMS: 300, fallbackTimeoutMS: 0, wantUpperMS: 2500},
		{name: "explicit shorter fallback timeout wins", recoverTimeoutMS: 1000, fallbackTimeoutMS: 150, wantUpperMS: 1500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &batchFakeHelper{
				tree:              batchTestTree(),
				actCodes:          []string{"element_unavailable"},
				blockActRemaining: 1,
			}
			svc := newBatchTestService(t, h)
			openBatchLease(t, svc, "TextEdit", 1)

			fallback := proto.ControlBatchStep{
				Kind:   proto.ControlBatchKindAct,
				Action: &proto.PersonaControlAction{Op: "press", Key: "escape"},
			}
			if tc.fallbackTimeoutMS > 0 {
				fallback.TimeoutMS = tc.fallbackTimeoutMS
			}
			batch := proto.ControlBatch{
				ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 10000,
				Steps: []proto.ControlBatchStep{
					{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
					{Kind: proto.ControlBatchKindRecover, TimeoutMS: tc.recoverTimeoutMS, Fallback: &fallback},
				},
			}
			start := time.Now()
			res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
				Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
			})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("transport error: %v", err)
			}
			if res == nil || res.OK || res.Code != controlCodeTimeout || res.Batch == nil || !res.Batch.Halted {
				t.Fatalf("batch = %+v, want halted %s", res, controlCodeTimeout)
			}
			if len(res.Batch.Steps) != 2 {
				t.Fatalf("receipt = %+v", res.Batch)
			}
			failed := res.Batch.Steps[0]
			recover := res.Batch.Steps[1]
			if failed.Status != proto.ControlBatchStatusFailed || failed.Code != "element_unavailable" {
				t.Fatalf("trigger step = %+v", failed)
			}
			if recover.Kind != proto.ControlBatchKindRecover ||
				recover.Status != proto.ControlBatchStatusFailed ||
				recover.Code != controlCodeTimeout || !recover.RecoverUsed {
				t.Fatalf("recover receipt = %+v, want failed timeout with recover_used", recover)
			}
			if recover.ElapsedMS <= 0 || recover.ElapsedMS > tc.wantUpperMS {
				t.Fatalf("recover elapsed %dms exceeds the bound %dms (batch budget 10000ms): %+v",
					recover.ElapsedMS, tc.wantUpperMS, recover)
			}
			if elapsed > time.Duration(tc.wantUpperMS)*time.Millisecond {
				t.Fatalf("batch elapsed %s exceeds the recover bound %dms; the fallback waited for the batch budget",
					elapsed, tc.wantUpperMS)
			}
		})
	}
}

func TestControlBatchHaltsFailClosedOnHumanPreemption(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree(), actCodes: []string{"", "human_preempted"}}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:2"}},
			{Kind: proto.ControlBatchKindAssert, Assertion: "exists", Ref: "e:1"},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
	})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res.OK || res.Code != controlCodeHumanPreempted || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("preempted batch = %+v", res)
	}
	if res.Batch.Steps[0].Status != "ok" || res.Batch.Steps[1].Status != "failed" ||
		res.Batch.Steps[1].Code != controlCodeHumanPreempted || res.Batch.Steps[2].Status != "skipped" {
		t.Fatalf("receipt steps = %+v", res.Batch.Steps)
	}
	if mods, buttons := svc.arbiter.Held(); len(mods) != 0 || len(buttons) != 0 {
		t.Fatalf("held after preempt: %v %v", mods, buttons)
	}

	// A batch started after a local human preemption is refused before any step with a receipt.
	openBatchLease(t, svc, "TextEdit", 1)
	if _, err := svc.Control(context.Background(), proto.PersonaControlRequest{Op: "preempt"}); err != nil {
		t.Fatal(err)
	}
	_, leaseEpoch, _, _, _ := svc.arbiter.Status()
	batch2 := batch
	batch2.LeaseEpoch = leaseEpoch + 1
	res2, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res2.OK || res2.Batch == nil || !res2.Batch.Halted || res2.Batch.Code != controlCodeHumanPreempted {
		t.Fatalf("stale batch = %+v", res2)
	}
	if len(res2.Batch.Steps) != len(batch2.Steps) || res2.Batch.Steps[0].Status != "failed" ||
		res2.Batch.Steps[1].Status != "skipped" {
		t.Fatalf("stale batch receipts = %+v", res2.Batch.Steps)
	}
}

func TestControlBatchHaltsOnProtectedApp(t *testing.T) {
	old := currentControlDialer()
	SetControlDialer(nil)
	t.Cleanup(func() { SetControlDialer(old) })

	svc := newControlService()
	svc.protectedTarget = func(string, int, int) bool { return true }
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, Ref: "e:1"},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", App: "System Settings", Batch: &batch,
	})
	if err != nil || res.OK || res.Code != controlCodeProtected {
		t.Fatalf("protected batch = %+v err=%v", res, err)
	}
	if res.Batch == nil || !res.Batch.Halted || res.Batch.Steps[0].Code != controlCodeProtected ||
		res.Batch.Steps[1].Status != "skipped" {
		t.Fatalf("protected receipt = %+v", res.Batch)
	}

	// A pid-only target with no resolver is fail-closed, and a resolved protected pid is refused.
	svc2 := newControlService()
	svc2.protectedTarget = func(app string, _, _ int) bool { return app == "System Settings" }
	res2, err := svc2.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", PID: 4242, Batch: &batch,
	})
	if err != nil || res2.OK || res2.Code != controlCodeProtected {
		t.Fatalf("unresolved pid batch = %+v err=%v", res2, err)
	}
	svc2.resolveAppByPID = func(int) (string, string) { return "System Settings", "com.apple.systempreferences" }
	res3, err := svc2.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", PID: 4242, Batch: &batch,
	})
	if err != nil || res3.OK || res3.Code != controlCodeProtected {
		t.Fatalf("resolved protected pid batch = %+v err=%v", res3, err)
	}
}

func TestControlBatchBindsRevisions(t *testing.T) {
	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	base := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{{Kind: proto.ControlBatchKindAssert, Assertion: "exists", Ref: "e:1"}},
	}
	cases := []struct {
		name    string
		mutate  func(*proto.PersonaControlRequest, *proto.ControlBatch)
		wantErr string
	}{
		{"envelope approval mismatch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			r.ApprovalRevision = 2
		}, controlCodeApprovalStale},
		{"envelope lease mismatch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			r.LeaseEpoch = 9
		}, controlCodeStaleEpoch},
		{"envelope tree mismatch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			r.TreeRevision = 99
		}, controlCodeTreeStale},
		{"live tree mismatch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			b.TreeRevision = 8
		}, controlCodeTreeStale},
		{"invalid batch", func(r *proto.PersonaControlRequest, b *proto.ControlBatch) {
			b.Steps = nil
		}, controlCodeInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := base
			req := proto.PersonaControlRequest{Op: "batch", Session: "s", App: "TextEdit", Batch: &b}
			tc.mutate(&req, &b)
			res, err := svc.Control(context.Background(), req)
			if err != nil || res.OK || res.Code != tc.wantErr {
				t.Fatalf("batch = %+v err=%v, want code %s", res, err, tc.wantErr)
			}
		})
	}
}

func TestControlBatchPreservesAmbiguousTarget(t *testing.T) {
	tree := batchTestTree()
	tree.Elements = append(tree.Elements, proto.PersonaControlElement{Ref: "e:3", Role: "AXButton", Title: "Save", Enabled: true})
	h := &batchFakeHelper{tree: tree}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)

	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, Role: "AXButton", Title: "Save"},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Code != "ambiguous_target" || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("ambiguous batch = %+v", res)
	}
	if res.Batch.Steps[0].Code != "ambiguous_target" || res.Batch.Steps[1].Status != "skipped" {
		t.Fatalf("ambiguous receipts = %+v", res.Batch.Steps)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.actCalls != 0 {
		t.Fatalf("ambiguous target ran an act: %d", h.actCalls)
	}

	// A helper-level ambiguous_target refusal on tree is preserved and never wrapped as a successful tree.
	h2 := &batchFakeHelper{tree: batchTestTree(), treeCode: "ambiguous_target"}
	svc2 := newBatchTestService(t, h2)
	openBatchLeaseExpectFailure := func() {
		t.Helper()
		if lease, err := svc2.Control(context.Background(), proto.PersonaControlRequest{
			Op: "open_lease", Session: "s", App: "TextEdit", ApprovalRevision: 1,
		}); err != nil || !lease.OK {
			t.Fatalf("lease = %+v err=%v", lease, err)
		}
	}
	openBatchLeaseExpectFailure()
	res2, err := svc2.Control(context.Background(), proto.PersonaControlRequest{Op: "tree", App: "TextEdit"})
	if err != nil || res2.OK || res2.Code != "ambiguous_target" || res2.Tree != nil {
		t.Fatalf("helper ambiguous tree = %+v err=%v", res2, err)
	}
}

func TestControlBatchCandidateGovernanceWrapper(t *testing.T) {
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "click", Ref: "e:1"}},
		},
	}
	candidate := proto.NewControlBatchCandidate(batch, "System Settings", "trace-1")
	if err := ValidateControlBatchCandidate(candidate); err == nil || !strings.Contains(err.Error(), "protected app") {
		t.Fatalf("protected candidate = %v", err)
	}
	clean := proto.NewControlBatchCandidate(batch, "TextEdit", "trace-2")
	if err := ValidateControlBatchCandidate(clean); err != nil {
		t.Fatalf("clean candidate: %v", err)
	}
	if _, err := PromoteControlBatchCandidate(clean, "", 1); err == nil {
		t.Fatal("promotion without approver succeeded")
	}
	promoted, err := PromoteControlBatchCandidate(clean, "owner", 4)
	if err != nil || promoted.Approval != proto.ControlBatchApprovalApproved || promoted.OwnerApprovalRevision != 4 {
		t.Fatalf("promotion = %+v err=%v", promoted, err)
	}
}

func TestControlBatchFindFillByIDConsumesSecretOnce(t *testing.T) {
	oldTaker := fillTaker
	ticket := "batch-fill-ticket-1"
	used := 0
	fillTaker = func(got string) [][]byte {
		if got != ticket || used > 0 {
			return nil
		}
		used++
		return [][]byte{[]byte("s3cret")}
	}
	t.Cleanup(func() { fillTaker = oldTaker })

	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "pw", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw"}},
		},
	}
	req := proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	}
	sec := &proto.ComputerSecretFill{
		Ticket: ticket, App: "com.apple.TextEdit",
		Items: []proto.BrowserSecretItem{{Ref: "$pw", Kind: proto.SecretKindConcealed}},
	}
	res, err := svc.ControlWithSecrets(context.Background(), req, sec)
	if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK || res.Batch.Executed != 2 {
		t.Fatalf("find -> fill($id) = %+v err=%v", res, err)
	}
	if len(res.Batch.Steps) != 2 || res.Batch.Steps[0].Status != "ok" || res.Batch.Steps[1].Status != "ok" {
		t.Fatalf("receipt = %+v", res.Batch.Steps)
	}
	h.mu.Lock()
	sawFill := false
	for _, seen := range h.seen {
		if seen.Op == "act" && seen.Action != nil {
			sawFill = true
			if seen.Action.Op != "fill" || seen.Action.Ref != "e:2" || seen.Action.Text != "s3cret" {
				h.mu.Unlock()
				t.Fatalf("bound fill action = %+v", seen.Action)
			}
		}
	}
	h.mu.Unlock()
	if !sawFill || used != 1 {
		t.Fatalf("sawFill=%v ticketUses=%d, want true/1", sawFill, used)
	}

	// Reusing the same one-time ticket on a second batch fails closed before any step runs.
	replay, err := svc.ControlWithSecrets(context.Background(), req, sec)
	if err != nil {
		t.Fatalf("replay transport error: %v", err)
	}
	if replay.OK || replay.Code != "secret_unavailable" || replay.Batch == nil || !replay.Batch.Halted || replay.Batch.Executed != 0 {
		t.Fatalf("ticket replay = %+v batch=%+v", replay, replay.Batch)
	}

	// A missing ticket also fails closed with secret_unavailable.
	missing, err := svc.ControlWithSecrets(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("missing ticket transport error: %v", err)
	}
	if missing.OK || missing.Code != "secret_unavailable" || missing.Batch == nil || !missing.Batch.Halted {
		t.Fatalf("missing ticket = %+v batch=%+v", missing, missing.Batch)
	}
}

func TestControlBatchDuplicateFillReuseFailsClosed(t *testing.T) {
	oldTaker := fillTaker
	ticket := "batch-fill-ticket-dup"
	used := 0
	fillTaker = func(got string) [][]byte {
		if got != ticket || used > 0 {
			return nil
		}
		used++
		return [][]byte{[]byte("s3cret")}
	}
	t.Cleanup(func() { fillTaker = oldTaker })

	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "pw", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw"}},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw"}},
		},
	}
	sec := &proto.ComputerSecretFill{
		Ticket: ticket, App: "com.apple.TextEdit",
		Items: []proto.BrowserSecretItem{{Ref: "$pw", Kind: proto.SecretKindConcealed}},
	}
	res, err := svc.ControlWithSecrets(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	}, sec)
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res.OK || res.Code != "secret_unavailable" || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("duplicate fill reuse = %+v batch=%+v", res, res.Batch)
	}
	if len(res.Batch.Steps) != 3 || res.Batch.Steps[0].Status != "ok" || res.Batch.Steps[1].Status != "ok" ||
		res.Batch.Steps[2].Status != "failed" || res.Batch.Steps[2].Code != "secret_unavailable" {
		t.Fatalf("receipt steps = %+v", res.Batch.Steps)
	}
	h.mu.Lock()
	acts := h.actCalls
	h.mu.Unlock()
	if acts != 1 || used != 1 {
		t.Fatalf("act calls=%d ticket uses=%d, want 1/1", acts, used)
	}
}

func TestControlBatchMissingOrMismatchedSecretTicketFailsClosed(t *testing.T) {
	oldTaker := fillTaker
	fillTaker = func(string) [][]byte { return [][]byte{[]byte("s3cret")} }
	t.Cleanup(func() { fillTaker = oldTaker })

	h := &batchFakeHelper{tree: batchTestTree()}
	svc := newBatchTestService(t, h)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "pw", Query: "Name", Role: "AXTextField", TimeoutMS: 1000},
			{Kind: proto.ControlBatchKindAct, Action: &proto.PersonaControlAction{Op: "fill", Ref: "$pw"}},
		},
	}
	req := proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	}
	wrong := &proto.ComputerSecretFill{
		Ticket: "ticket-wrong-ref", App: "com.apple.TextEdit",
		Items: []proto.BrowserSecretItem{{Ref: "e:2", Kind: proto.SecretKindConcealed}},
	}
	res, err := svc.ControlWithSecrets(context.Background(), req, wrong)
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res.OK || res.Code != "secret_unavailable" || res.Batch == nil || !res.Batch.Halted || res.Batch.Executed != 0 {
		t.Fatalf("mismatched ticket = %+v batch=%+v", res, res.Batch)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.actCalls != 0 {
		t.Fatalf("mismatched ticket still executed %d act call(s)", h.actCalls)
	}
}

func TestPersonaNativeStatusAvailableWithoutCuaDriver(t *testing.T) {
	oldSvc := controlSvc
	oldDialer := currentControlDialer()
	oldCua := cuaBin
	h := &batchFakeHelper{tree: batchTestTree()}
	t.Cleanup(func() {
		controlSvc.dropSession()
		controlSvc = oldSvc
		SetControlDialer(oldDialer)
		cuaBin = oldCua
	})
	cuaBin = func() string { return "" }
	controlSvc = newControlService()
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) {
		server, client := net.Pipe()
		go h.serve(server)
		return client, nil
	}))

	status := computerStatusFor(context.Background(), personaNativeBackend)
	if status.Backend != personaNativeBackend || status.PersonaControl == nil || !status.PersonaControl.Available {
		t.Fatalf("persona_native status with helper = %+v", status)
	}
	if !status.Installed || !status.Ready {
		t.Fatalf("helper available without Cua Driver must report installed and ready: %+v", status)
	}
	if status.Note == "" || !strings.Contains(status.Note, "persona_native") || strings.Contains(status.Note, "Cua Driver") {
		t.Fatalf("persona_native note = %q", status.Note)
	}
	auto := computerStatusFor(context.Background(), "auto")
	if auto.Backend != personaNativeBackend || !auto.Installed || !auto.Ready || auto.Note != status.Note {
		t.Fatalf("auto status with persona helper = %+v", auto)
	}
}

func TestPersonaNativeBackendSelectionAndStatus(t *testing.T) {
	oldSvc := controlSvc
	oldDialer := currentControlDialer()
	t.Cleanup(func() {
		controlSvc = oldSvc
		SetControlDialer(oldDialer)
	})
	controlSvc = newControlService()
	SetControlDialer(nil)

	unavailable := computerStatusFor(context.Background(), personaNativeBackend)
	if unavailable.Backend != personaNativeBackend || unavailable.PersonaControl == nil || unavailable.PersonaControl.Available {
		t.Fatalf("unavailable persona_native status = %+v", unavailable)
	}
	if unavailable.Ready || unavailable.Note == "" {
		t.Fatalf("unavailable persona_native must fail closed with an actionable note: %+v", unavailable)
	}
	auto := computerStatusFor(context.Background(), "auto")
	if auto.Backend == personaNativeBackend {
		t.Fatalf("auto picked unavailable persona_native: %+v", auto)
	}
	if cua := computerStatusFor(context.Background(), "cua"); cua.Backend != "cua" {
		t.Fatalf("cua status = %+v", cua)
	}
	if lcu := computerStatusFor(context.Background(), "lcu"); lcu.Backend != "lcu" {
		t.Fatalf("lcu status = %+v", lcu)
	}

	h := &batchFakeHelper{tree: batchTestTree()}
	SetControlDialer(controlDialerFunc(func(context.Context) (net.Conn, error) {
		server, client := net.Pipe()
		go h.serve(server)
		return client, nil
	}))
	available := computerStatusFor(context.Background(), personaNativeBackend)
	if available.Backend != personaNativeBackend || available.PersonaControl == nil || !available.PersonaControl.Available {
		t.Fatalf("available persona_native status = %+v", available)
	}
	auto2 := computerStatusFor(context.Background(), "auto")
	if auto2.Backend != personaNativeBackend {
		t.Fatalf("auto did not prefer available persona_native: %+v", auto2)
	}

	// Explicit persona_native refuses computer.inspect instead of running Cua Driver.
	if _, err := Inspect(context.Background(), json.RawMessage(`{"backend":"persona_native"}`)); err == nil ||
		!strings.Contains(err.Error(), "persona_native") {
		t.Fatalf("Inspect explicit persona_native err = %v", err)
	}

	// Auto routes a served tool (tree) to the native kernel when the helper is available.
	controlSvc = newControlService()
	res, err := Call(context.Background(), json.RawMessage(`{"backend":"auto","tool":"tree","args":{"app":"TextEdit"}}`), nil)
	if err != nil || res == nil || !strings.Contains(string(res.Output), `"tree"`) {
		t.Fatalf("Call auto tree = %+v err=%v", res, err)
	}
	controlSvc.dropSession()
}
