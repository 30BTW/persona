package nodecua

// persona_control_batch.go executes the typed ControlBatch DSL (persona_batch_v1, BATCH-DSL-GAP-002) on the
// persona_native backend. The DSL is statically validated first, binds approval_revision/lease_epoch/tree_revision on
// every execution, revalidates the single-writer lease before every step, and returns a deterministic per-step
// receipt. Human preemption, a protected app, a stale epoch/revision, a timeout or any helper refusal halts the batch
// fail-closed; no step replays and no third-party backend is consulted.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	controlBatchPollInterval = 20 * time.Millisecond
	controlCodeTimeout       = "timeout"
)

type batchStepOutcome struct {
	ok          bool
	code        string
	reason      string
	resolvedRef string
}

type batchExecState struct {
	req               proto.PersonaControlRequest
	target            controlTarget
	secrets           map[string]string
	boundRefs         map[string]string
	lastTree          *proto.PersonaControlTree
	treeRevision      int64
	batchTreeRevision int64
	deadline          time.Time
}

func (st *batchExecState) remainingTimeout(stepTimeoutMS int) time.Duration {
	remaining := time.Until(st.deadline)
	if remaining <= 0 {
		return 0
	}
	if stepTimeoutMS > 0 {
		if step := time.Duration(stepTimeoutMS) * time.Millisecond; step < remaining {
			return step
		}
	}
	return remaining
}

// batchCallTimedOut reports whether a helper call failed because this step's deadline fired. The connection read
// deadline can wake the caller before the context timer records ctx.Err(), so a transport timeout error counts too.
func batchCallTimedOut(ctx context.Context, err error) bool {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// executeBatch validates and runs one typed ControlBatch, returning a PersonaControlResult carrying the structured
// ControlBatchReceipt. Transport failures are reported in the result (as for the other control ops), never as a Go
// error, so the receipt is always available to the caller.
func (s *controlService) executeBatch(ctx context.Context, req proto.PersonaControlRequest, target controlTarget, secrets *proto.ComputerSecretFill) (*proto.PersonaControlResult, error) {
	start := time.Now()
	batch := req.Batch
	if batch == nil {
		return batchFailureResult(req.Op, controlCodeInvalidRequest, "batch is required", nil, start), nil
	}
	if err := batch.Validate(); err != nil {
		return batchFailureResult(req.Op, controlCodeInvalidRequest, err.Error(), nil, start), nil
	}
	if req.ApprovalRevision != 0 && req.ApprovalRevision != batch.ApprovalRevision {
		return batchFailureResult(req.Op, controlCodeApprovalStale, "batch approval_revision does not match the request", nil, start), nil
	}
	if req.LeaseEpoch != 0 && req.LeaseEpoch != batch.LeaseEpoch {
		return batchFailureResult(req.Op, controlCodeStaleEpoch, "batch lease_epoch does not match the request", nil, start), nil
	}
	if req.TreeRevision != 0 && req.TreeRevision != batch.TreeRevision {
		return batchFailureResult(req.Op, controlCodeTreeStale, "batch tree_revision does not match the request", nil, start), nil
	}
	req.ApprovalRevision = batch.ApprovalRevision
	req.LeaseEpoch = batch.LeaseEpoch
	req.TreeRevision = batch.TreeRevision

	// A pid-only target is resolved to its app before protection: an unresolved pid is fail-closed, never guessed.
	if req.App == "" && req.PID != 0 {
		if s.resolveAppByPID != nil {
			req.App, _ = s.resolveAppByPID(req.PID)
		}
		if req.App == "" {
			return batchHaltedBeforeExecution(req, batch, controlCodeProtected,
				"target pid could not be resolved to a running app", s.arbiter, start), nil
		}
		target.App = req.App
	}
	// Protected apps never receive a batch, not even a read step, and never fall back to another target.
	if s.protectedTarget(req.App, req.PID, req.WindowID) || protectedTargetName(target) {
		s.arbiter.SetProtected(true)
		return batchHaltedBeforeExecution(req, batch, controlCodeProtected, "protected app", s.arbiter, start), nil
	}
	if d := s.arbiter.CheckWrite(req.LeaseEpoch, req.ApprovalRevision, req.TreeRevision, target, req.App, req.PID, req.WindowID, true); !d.Accepted {
		d.Code = s.preemptCode(d)
		return batchHaltedBeforeExecution(req, batch, d.Code, "batch rejected before execution", s.arbiter, start), nil
	}
	secretValues, err := resolveBatchSecrets(secrets, batch, req.App)
	if err != nil {
		return batchHaltedBeforeExecution(req, batch, "secret_unavailable", err.Error(), s.arbiter, start), nil
	}

	state := &batchExecState{
		req:               req,
		target:            target,
		secrets:           secretValues,
		boundRefs:         map[string]string{},
		treeRevision:      batch.TreeRevision,
		batchTreeRevision: batch.TreeRevision,
		deadline:          start.Add(time.Duration(batch.TotalTimeoutMS) * time.Millisecond),
	}
	receipts := make([]proto.ControlBatchStepReceipt, 0, len(batch.Steps))
	executed := 0
	halted := false
	failCode, failReason := "", ""
	prevFailed := false

	for i := 0; i < len(batch.Steps); i++ {
		step := batch.Steps[i]
		if time.Now().After(state.deadline) {
			halted = true
			failCode, failReason = controlCodeTimeout, "batch total_timeout_ms exceeded"
			receipts = append(receipts, proto.ControlBatchStepReceipt{
				Index: i, ID: step.ID, Kind: step.Kind, Status: proto.ControlBatchStatusFailed,
				Code: failCode, Reason: failReason, TreeRevision: state.treeRevision, LeaseEpoch: req.LeaseEpoch,
			})
			break
		}
		if d := s.arbiter.CheckWrite(req.LeaseEpoch, req.ApprovalRevision, state.treeRevision, target, req.App, req.PID, req.WindowID, true); !d.Accepted {
			halted = true
			code := s.preemptCode(d)
			failCode, failReason = code, "lease is no longer valid"
			receipts = append(receipts, proto.ControlBatchStepReceipt{
				Index: i, ID: step.ID, Kind: step.Kind, Status: proto.ControlBatchStatusFailed,
				Code: code, Reason: failReason, TreeRevision: state.treeRevision, LeaseEpoch: d.LeaseEpoch,
			})
			break
		}
		if step.Kind == proto.ControlBatchKindRecover {
			if !prevFailed {
				receipts = append(receipts, proto.ControlBatchStepReceipt{
					Index: i, ID: step.ID, Kind: step.Kind, Status: proto.ControlBatchStatusSkipped,
					Code: "recover_not_needed", TreeRevision: state.treeRevision, LeaseEpoch: req.LeaseEpoch,
				})
				continue
			}
			stepStart := time.Now()
			// The recover step's own timeout_ms bounds its fallback execution. Copy the fallback so the bound is
			// applied to this execution only: an explicit shorter fallback timeout wins, otherwise the recover
			// timeout is used; executeBatchStep still clamps both against the remaining batch budget.
			fallback := *step.Fallback
			if step.TimeoutMS > 0 {
				if fallback.TimeoutMS <= 0 || fallback.TimeoutMS > step.TimeoutMS {
					fallback.TimeoutMS = step.TimeoutMS
				}
			}
			out := s.executeBatchStep(ctx, state, fallback)
			status := proto.ControlBatchStatusOK
			if !out.ok {
				status = proto.ControlBatchStatusFailed
			}
			receipts = append(receipts, proto.ControlBatchStepReceipt{
				Index: i, ID: step.ID, Kind: step.Kind, Status: status, Code: out.code, Reason: out.reason,
				ElapsedMS: time.Since(stepStart).Milliseconds(), TreeRevision: state.treeRevision,
				LeaseEpoch: req.LeaseEpoch, ResolvedRef: out.resolvedRef, RecoverUsed: true,
			})
			executed++
			if !out.ok {
				halted = true
				failCode, failReason = out.code, out.reason
				break
			}
			prevFailed = false
			continue
		}
		stepStart := time.Now()
		out := s.executeBatchStep(ctx, state, step)
		status := proto.ControlBatchStatusOK
		if !out.ok {
			status = proto.ControlBatchStatusFailed
		}
		receipts = append(receipts, proto.ControlBatchStepReceipt{
			Index: i, ID: step.ID, Kind: step.Kind, Status: status, Code: out.code, Reason: out.reason,
			ElapsedMS: time.Since(stepStart).Milliseconds(), TreeRevision: state.treeRevision,
			LeaseEpoch: req.LeaseEpoch, ResolvedRef: out.resolvedRef,
		})
		executed++
		if !out.ok {
			prevFailed = true
			if i+1 < len(batch.Steps) && batch.Steps[i+1].Kind == proto.ControlBatchKindRecover {
				continue
			}
			halted = true
			failCode, failReason = out.code, out.reason
			break
		}
		prevFailed = false
	}

	for j := len(receipts); j < len(batch.Steps); j++ {
		step := batch.Steps[j]
		receipts = append(receipts, proto.ControlBatchStepReceipt{
			Index: j, ID: step.ID, Kind: step.Kind, Status: proto.ControlBatchStatusSkipped,
			Code: "halted", TreeRevision: state.treeRevision, LeaseEpoch: req.LeaseEpoch,
		})
	}

	_, leaseEpoch, humanEpoch, _, _ := s.arbiter.Status()
	if leaseEpoch == 0 {
		leaseEpoch = req.LeaseEpoch
	}
	receipt := &proto.ControlBatchReceipt{
		OK:               !halted,
		Steps:            receipts,
		Executed:         executed,
		Halted:           halted,
		Code:             failCode,
		Reason:           failReason,
		LeaseEpoch:       leaseEpoch,
		HumanEpoch:       humanEpoch,
		ApprovalRevision: req.ApprovalRevision,
		TreeRevision:     state.treeRevision,
		ElapsedMS:        time.Since(start).Milliseconds(),
	}
	return &proto.PersonaControlResult{
		OK:               !halted,
		Op:               req.Op,
		Code:             failCode,
		Reason:           failReason,
		LeaseEpoch:       leaseEpoch,
		HumanEpoch:       humanEpoch,
		ApprovalRevision: req.ApprovalRevision,
		TreeRevision:     state.treeRevision,
		Accepted:         executed,
		Batch:            receipt,
	}, nil
}

func (s *controlService) preemptCode(d arbiterDecision) string {
	if d.Code == controlCodeStaleEpoch {
		if status, _, _, _, _ := s.arbiter.Status(); status == controlStatusHuman {
			return controlCodeHumanPreempted
		}
	}
	return d.Code
}

func batchFailureResult(op, code, reason string, receipt *proto.ControlBatchReceipt, start time.Time) *proto.PersonaControlResult {
	if receipt == nil {
		receipt = &proto.ControlBatchReceipt{OK: false, Halted: true, Code: code, Reason: reason}
	}
	receipt.OK = false
	receipt.Halted = true
	receipt.Code = code
	receipt.Reason = reason
	if receipt.ElapsedMS == 0 {
		receipt.ElapsedMS = time.Since(start).Milliseconds()
	}
	return &proto.PersonaControlResult{OK: false, Op: op, Code: code, Reason: reason, Batch: receipt}
}

// batchHaltedBeforeExecution builds a fail-closed result with deterministic per-step receipts for a batch refused
// before any step ran: step 0 is failed with the refusal code and the remaining steps are skipped (halted).
func batchHaltedBeforeExecution(req proto.PersonaControlRequest, batch *proto.ControlBatch, code, reason string, a *arbiter, start time.Time) *proto.PersonaControlResult {
	_, leaseEpoch, humanEpoch, _, _ := a.Status()
	if leaseEpoch == 0 {
		leaseEpoch = req.LeaseEpoch
	}
	receipts := make([]proto.ControlBatchStepReceipt, 0, len(batch.Steps))
	for i, step := range batch.Steps {
		status, stepCode := proto.ControlBatchStatusSkipped, "halted"
		if i == 0 {
			status, stepCode = proto.ControlBatchStatusFailed, code
		}
		receipts = append(receipts, proto.ControlBatchStepReceipt{
			Index: i, ID: step.ID, Kind: step.Kind, Status: status, Code: stepCode, Reason: reason,
			TreeRevision: batch.TreeRevision, LeaseEpoch: req.LeaseEpoch,
		})
	}
	receipt := &proto.ControlBatchReceipt{
		OK:               false,
		Steps:            receipts,
		Halted:           true,
		Code:             code,
		Reason:           reason,
		LeaseEpoch:       leaseEpoch,
		HumanEpoch:       humanEpoch,
		ApprovalRevision: req.ApprovalRevision,
		TreeRevision:     batch.TreeRevision,
		ElapsedMS:        time.Since(start).Milliseconds(),
	}
	return &proto.PersonaControlResult{
		OK: false, Op: req.Op, Code: code, Reason: reason,
		LeaseEpoch: leaseEpoch, HumanEpoch: humanEpoch, ApprovalRevision: req.ApprovalRevision,
		TreeRevision: batch.TreeRevision, Batch: receipt,
	}
}

func resolveBatchSecrets(secrets *proto.ComputerSecretFill, batch *proto.ControlBatch, targetApp string) (map[string]string, error) {
	if secrets == nil {
		return nil, nil
	}
	var actions []proto.PersonaControlAction
	collectControlBatchFillActions(batch.Steps, &actions)
	if len(actions) == 0 {
		return nil, errors.New("fill ticket has no matching fill action")
	}
	if err := resolveControlSecrets(secrets, actions, targetApp); err != nil {
		return nil, err
	}
	// Values stay keyed by the fill action's raw ref ($id binding or literal element ref). batchAct matches the raw or
	// resolved ref and deletes the entry after the first use so a replayed or duplicate fill fails closed.
	out := make(map[string]string, len(actions))
	for _, act := range actions {
		if act.Op == "fill" && act.Ref != "" && act.Text != "" {
			out[act.Ref] = act.Text
		}
	}
	return out, nil
}

func collectControlBatchFillActions(steps []proto.ControlBatchStep, out *[]proto.PersonaControlAction) {
	for _, step := range steps {
		if step.Action != nil && step.Action.Op == "fill" {
			*out = append(*out, *step.Action)
		}
		if step.Fallback != nil {
			collectControlBatchFillActions([]proto.ControlBatchStep{*step.Fallback}, out)
		}
	}
}

func (s *controlService) executeBatchStep(ctx context.Context, state *batchExecState, step proto.ControlBatchStep) batchStepOutcome {
	timeout := state.remainingTimeout(step.TimeoutMS)
	if timeout <= 0 {
		return batchStepOutcome{code: controlCodeTimeout, reason: "no remaining batch timeout budget"}
	}
	stepCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch step.Kind {
	case proto.ControlBatchKindFind:
		return s.batchFind(stepCtx, state, step)
	case proto.ControlBatchKindAct:
		return s.batchAct(stepCtx, state, step)
	case proto.ControlBatchKindWait:
		return s.batchWait(stepCtx, state, step)
	case proto.ControlBatchKindAssert:
		return s.batchAssert(stepCtx, state, step)
	default:
		return batchStepOutcome{code: controlCodeInvalidRequest, reason: "unknown step kind " + string(step.Kind)}
	}
}
func (s *controlService) batchReadTree(ctx context.Context, state *batchExecState) (*proto.PersonaControlTree, string, string) {
	req := state.req
	req.Op = "tree"
	req.Action = nil
	req.Actions = nil
	req.Batch = nil
	resp, _, err := s.callHelper(ctx, req)
	if err != nil {
		if batchCallTimedOut(ctx, err) {
			return nil, controlCodeTimeout, "step timed out reading the semantic tree"
		}
		return nil, controlCodeUnavailable, err.Error()
	}
	if resp == nil || !resp.OK {
		code, reason := controlCodeInvalidRequest, "helper refused the tree read"
		if resp != nil {
			if resp.Code != "" {
				code = resp.Code
			}
			if resp.Reason != "" {
				reason = resp.Reason
			}
		}
		return nil, code, reason
	}
	if resp.Tree == nil {
		return nil, controlCodeInvalidRequest, "helper returned no semantic tree"
	}
	s.arbiter.SetTreeRevision(resp.Tree.Revision)
	state.treeRevision = resp.Tree.Revision
	state.lastTree = resp.Tree
	return resp.Tree, "", ""
}

func (s *controlService) batchFind(ctx context.Context, state *batchExecState, step proto.ControlBatchStep) batchStepOutcome {
	tree, code, reason := s.batchReadTree(ctx, state)
	if code != "" {
		return batchStepOutcome{code: code, reason: reason}
	}
	ref, _, code, reason := controlBatchResolveTarget(step, tree, state.boundRefs)
	if code != "" {
		return batchStepOutcome{code: code, reason: reason}
	}
	if step.ID != "" {
		state.boundRefs[string(step.ID)] = ref
	}
	return batchStepOutcome{ok: true, resolvedRef: ref}
}

func (s *controlService) batchAct(ctx context.Context, state *batchExecState, step proto.ControlBatchStep) batchStepOutcome {
	act := *step.Action
	rawRef := act.Ref
	if strings.HasPrefix(strings.TrimSpace(act.Ref), "$") {
		id := strings.TrimPrefix(strings.TrimSpace(act.Ref), "$")
		ref, ok := state.boundRefs[id]
		if !ok || ref == "" {
			return batchStepOutcome{code: "element_unavailable", reason: "unbound find reference $" + id}
		}
		act.Ref = ref
	}
	if act.Op == "fill" && act.Text == "" {
		// The fill action may reference a find binding ($id) while the ticket was issued for that raw binding, or it
		// may name the resolved element ref directly. Match both, then consume once so the value cannot be replayed.
		v := state.secrets[rawRef]
		if v == "" {
			v = state.secrets[act.Ref]
		}
		if v == "" {
			return batchStepOutcome{code: "secret_unavailable", reason: "no approved value for target element"}
		}
		delete(state.secrets, rawRef)
		delete(state.secrets, act.Ref)
		act.Text = v
	}
	d := s.arbiter.BeginAction(state.req.LeaseEpoch, state.req.ApprovalRevision, state.treeRevision,
		state.target, state.req.App, state.req.PID, state.req.WindowID, act)
	if !d.Accepted {
		return batchStepOutcome{code: s.preemptCode(d), reason: "action refused by the arbiter"}
	}
	hold := act.Op == "key_down" || act.Op == "button_down" || act.Op == "mouse_down"
	wireReq := state.req
	wireReq.Op = "act"
	wireReq.Action = &act
	wireReq.Actions = nil
	wireReq.Batch = nil
	wireReq.TreeRevision = state.treeRevision
	resp, _, err := s.callHelper(ctx, wireReq)
	if err != nil {
		if !hold {
			s.arbiter.EndAction(state.req.LeaseEpoch, act.Modifiers, buttonsFor(act))
		}
		if batchCallTimedOut(ctx, err) {
			return batchStepOutcome{code: controlCodeTimeout, reason: "step timed out"}
		}
		return batchStepOutcome{code: controlCodeUnavailable, reason: err.Error()}
	}
	if resp != nil && !resp.OK {
		s.arbiter.RollbackHold(state.req.LeaseEpoch, act.Modifiers, buttonsFor(act))
		code, reason := resp.Code, resp.Reason
		if code == "" {
			code = controlCodeInvalidRequest
		}
		if code == controlCodeHumanPreempted {
			// The helper observed physical input: fence the local lease so no later step can act.
			s.arbiter.HumanPreempt()
		}
		if reason == "" {
			reason = "helper refused the action"
		}
		return batchStepOutcome{code: code, reason: reason}
	}
	if !hold {
		s.arbiter.EndAction(state.req.LeaseEpoch, act.Modifiers, buttonsFor(act))
	}
	if resp != nil && resp.Tree != nil {
		s.arbiter.SetTreeRevision(resp.Tree.Revision)
		state.treeRevision = resp.Tree.Revision
		state.lastTree = resp.Tree
	}
	if resp != nil && resp.TreeRevision > state.treeRevision {
		s.arbiter.SetTreeRevision(resp.TreeRevision)
		state.treeRevision = resp.TreeRevision
	}
	return batchStepOutcome{ok: true, resolvedRef: act.Ref}
}

func (s *controlService) batchAssert(ctx context.Context, state *batchExecState, step proto.ControlBatchStep) batchStepOutcome {
	tree, code, reason := s.batchReadTree(ctx, state)
	if code != "" {
		return batchStepOutcome{code: code, reason: reason}
	}
	ref, elem, code, reason := controlBatchResolveTarget(step, tree, state.boundRefs)
	if code == "ambiguous_target" {
		return batchStepOutcome{code: code, reason: reason}
	}
	if code == "element_not_found" {
		if step.Assertion == "absent" {
			return batchStepOutcome{ok: true}
		}
		return batchStepOutcome{code: "assertion_failed", reason: "expected element not found"}
	}
	if code != "" {
		return batchStepOutcome{code: code, reason: reason}
	}
	ok := false
	switch step.Assertion {
	case "exists":
		ok = elem != nil
	case "absent":
		ok = false
	case "enabled":
		ok = elem != nil && elem.Enabled
	case "disabled":
		ok = elem != nil && !elem.Enabled
	case "focused":
		ok = elem != nil && elem.Focused
	case "unfocused":
		ok = elem != nil && !elem.Focused
	case "title_equals":
		ok = elem != nil && elem.Title == step.Expected
	case "title_contains":
		ok = elem != nil && strings.Contains(elem.Title, step.Expected)
	}
	if !ok {
		return batchStepOutcome{code: "assertion_failed", reason: fmt.Sprintf("assert %s failed for %s", step.Assertion, ref)}
	}
	return batchStepOutcome{ok: true, resolvedRef: ref}
}

func (s *controlService) batchWait(ctx context.Context, state *batchExecState, step proto.ControlBatchStep) batchStepOutcome {
	for {
		tree, code, reason := s.batchReadTree(ctx, state)
		if code != "" {
			return batchStepOutcome{code: code, reason: reason}
		}
		met, ref, code, reason := controlBatchEvalWait(step, tree, state.boundRefs, state.batchTreeRevision)
		if code != "" {
			return batchStepOutcome{code: code, reason: reason}
		}
		if met {
			return batchStepOutcome{ok: true, resolvedRef: ref}
		}
		select {
		case <-ctx.Done():
			return batchStepOutcome{code: controlCodeTimeout, reason: "wait condition not met before timeout"}
		case <-time.After(controlBatchPollInterval):
		}
	}
}

func controlBatchEvalWait(step proto.ControlBatchStep, tree *proto.PersonaControlTree, bound map[string]string, batchTreeRevision int64) (bool, string, string, string) {
	if step.Condition == "tree_revision_changed" {
		return tree.Revision != batchTreeRevision, "", "", ""
	}
	ref, elem, code, reason := controlBatchResolveTarget(step, tree, bound)
	if code == "element_not_found" {
		return false, "", "", ""
	}
	if code != "" {
		return false, "", code, reason
	}
	switch step.Condition {
	case "element_exists":
		return true, ref, "", ""
	case "element_enabled":
		return elem != nil && elem.Enabled, ref, "", ""
	case "element_focused":
		return elem != nil && elem.Focused, ref, "", ""
	default:
		return false, "", controlCodeInvalidRequest, "unknown wait condition " + step.Condition
	}
}

// controlBatchResolveTarget resolves a find/assert/wait step to one element ref. A Ref is used directly (resolving
// "$<id>" bindings); Query/Role/Title filter the semantic tree. Zero matches fail with element_not_found; more than
// one match fails closed with ambiguous_target and never guesses another process or element.
func controlBatchResolveTarget(step proto.ControlBatchStep, tree *proto.PersonaControlTree, bound map[string]string) (string, *proto.PersonaControlElement, string, string) {
	ref := strings.TrimSpace(step.Ref)
	if ref != "" {
		if strings.HasPrefix(ref, "$") {
			id := strings.TrimPrefix(ref, "$")
			resolved, ok := bound[id]
			if !ok || resolved == "" {
				return "", nil, "element_unavailable", "unbound find reference $" + id
			}
			ref = resolved
		}
		if tree == nil {
			return "", nil, "element_not_found", "no semantic tree for ref " + ref
		}
		for i := range tree.Elements {
			if tree.Elements[i].Ref == ref {
				return ref, &tree.Elements[i], "", ""
			}
		}
		return "", nil, "element_not_found", "element not found: " + ref
	}
	if tree == nil {
		return "", nil, "element_not_found", "no semantic tree"
	}
	query := strings.ToLower(strings.TrimSpace(step.Query))
	role := strings.ToLower(strings.TrimSpace(string(step.Role)))
	title := strings.ToLower(strings.TrimSpace(step.Title))
	if query == "" && role == "" && title == "" {
		return "", nil, controlCodeInvalidRequest, "target lookup requires ref, query, role or title"
	}
	var matches []int
	for i := range tree.Elements {
		e := &tree.Elements[i]
		if role != "" && !controlBatchRoleMatches(e.Role, role) {
			continue
		}
		if title != "" && !strings.Contains(strings.ToLower(e.Title), title) {
			continue
		}
		if query != "" && !controlBatchQueryMatches(e, query) {
			continue
		}
		matches = append(matches, i)
	}
	switch len(matches) {
	case 0:
		return "", nil, "element_not_found", "no element matches the target lookup"
	case 1:
		e := &tree.Elements[matches[0]]
		return e.Ref, e, "", ""
	default:
		return "", nil, "ambiguous_target", fmt.Sprintf("ambiguous element target: %d elements match", len(matches))
	}
}

func controlBatchRoleMatches(role, want string) bool {
	r := strings.ToLower(role)
	if r == want {
		return true
	}
	return strings.TrimPrefix(r, "ax") == strings.TrimPrefix(want, "ax")
}

func controlBatchQueryMatches(e *proto.PersonaControlElement, query string) bool {
	for _, field := range []string{e.Title, e.Identifier, e.Help, e.Role} {
		if strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}
	return false
}

// ValidateControlBatchCandidate validates a candidate skill/template with the node's protected-app predicate.
func ValidateControlBatchCandidate(c proto.ControlBatchCandidate) error {
	return c.Validate(func(app string) bool { return protectedAppName(app, 0, 0) })
}

// PromoteControlBatchCandidate requires explicit owner approval and the governance checks before a reusable batch
// template may be saved or promoted.
func PromoteControlBatchCandidate(c proto.ControlBatchCandidate, approvedBy string, approvalRevision int64) (proto.ControlBatchCandidate, error) {
	return c.Promote(approvedBy, approvalRevision, func(app string) bool { return protectedAppName(app, 0, 0) })
}
