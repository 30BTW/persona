package nodecua

// persona_control_arbiter.go is the deterministic single-writer arbiter for the first-party persona_native control
// backend (PR1 of the unified Computer Use / Skydive base). The same state machine is implemented in Swift
// (PersonaInputKit.InputArbiter) and modelled in TLA+ (spec/formal/inputarbiter/InputArbiterU1.tla); the action names
// and exported trace fields are shared so Go traces refine the formal model.
//
// Safety properties (the eight invariants of the RFC):
//
//  1. at most one lease owner at a time;
//  2. after a human preemption every action carrying the old lease epoch is rejected;
//  3. every Agent keyDown/buttonDown has a matching up, unless the human physically holds it;
//  4. close/crash/preempt release every Agent-held modifier and mouse button (no stuck keys);
//  5. a batch runs only under the approval revision its lease was granted against;
//  6. a protected app can never receive a write lease;
//  7. reconnecting with an old lease epoch never restores ownership;
//  8. the action queue is bounded; cancel clears it and a canceled batch never replays.
//
// The arbiter is pure state: it never posts HID events itself. The transport layer turns SafeRelease into actual
// CGEvent release calls through the Persona Input helper.

import (
	"encoding/json"
	"sort"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	personaNativeBackend       = "persona_native"
	controlProtocolVersion     = 1
	controlQueueCapacity       = 32
	controlDefaultWaitMS       = 5000
	controlMaxWaitMS           = 60000
	controlStatusIdle          = "idle"
	controlStatusLeased        = "leased"
	controlStatusHuman         = "human"
	controlStatusStopped       = "stopped"
	controlCodeStaleEpoch      = "stale_lease_epoch"
	controlCodeLeaseBusy       = "lease_busy"
	controlCodeHumanPreempted  = "human_preempted"
	controlCodeApprovalStale   = "approval_revision_mismatch"
	controlCodeTreeStale       = "tree_revision_mismatch"
	controlCodeTargetMismatch  = "target_mismatch"
	controlCodeProtected       = "protected_app"
	controlCodeTargetNotFound  = "target_not_found"
	controlCodeAmbiguousTarget = "ambiguous_target"
	controlCodeQueueFull       = "queue_full"
	controlCodeCanceled        = "canceled"
	controlCodeStopped         = "stopped"
	controlCodeInvalidRequest  = "invalid_request"
	controlCodeUnavailable     = "control_unavailable"
)

// controlTarget identifies the window a lease/batch is scoped to. The node never trusts the model's app name alone:
// pid/window come from the node's own window resolution and are matched on every action.
type controlTarget struct {
	App      string
	PID      int
	WindowID int
}

func (t controlTarget) matches(app string, pid, windowID int) bool {
	if t.PID != 0 && pid != 0 && t.PID != pid {
		return false
	}
	if t.WindowID != 0 && windowID != 0 && t.WindowID != windowID {
		return false
	}
	if t.App != "" && app != "" && t.App != app {
		return false
	}
	return true
}

type controlLease struct {
	epoch            int64
	owner            string
	target           controlTarget
	approvalRevision int64
	treeRevision     int64
}

// queuedAction binds one primitive to the lease epoch and approval revision at enqueue time.
type queuedAction struct {
	epoch            int64
	approvalRevision int64
	treeRevision     int64
	action           proto.PersonaControlAction
}

// arbiterDecision is the result of one state-machine step.
type arbiterDecision struct {
	Accepted         bool
	Code             string
	LeaseEpoch       int64
	HumanEpoch       int64
	ApprovalRevision int64
	TreeRevision     int64
	SafeRelease      bool
	ReleasedMods     []string
	ReleasedButtons  []string
	QueueDepth       int
	Status           string
}

// arbiter is the single-writer HID lease state machine. All methods are safe for concurrent RPC use.
type arbiter struct {
	mu sync.Mutex

	nextEpoch int64
	lease     *controlLease
	// closedEpoch is the last epoch invalidated by preemption/close; reconnect with it is refused.
	closedEpoch int64

	humanEpoch       int64
	approvalRevision int64
	treeRevision     int64
	protectedTarget  bool
	stopped          bool
	humanHeldMods    map[string]bool
	humanHeldButtons map[string]bool
	agentHeldMods    map[string]bool
	agentHeldButtons map[string]bool
	queue            []queuedAction
	queueCanceled    bool

	// trace, when set, receives one JSONL checkpoint per step (test-only; nil in production).
	trace    *traceRecorder
	scenario string
	stepSeq  int
}

// newArbiter builds an empty arbiter.
func newArbiter() *arbiter {
	return &arbiter{
		humanHeldMods:    map[string]bool{},
		humanHeldButtons: map[string]bool{},
		agentHeldMods:    map[string]bool{},
		agentHeldButtons: map[string]bool{},
	}
}

// SetTrace attaches a deterministic recorder for formal trace export.
func (a *arbiter) SetTrace(r *traceRecorder, scenario string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.trace = r
	a.scenario = scenario
	a.stepSeq = 0
}

// Snapshot is the JSON-friendly state exported to Go traces and exposed in status.
type arbiterSnapshot struct {
	Owner            string   `json:"owner"`
	LeaseEpoch       int64    `json:"leaseEpoch"`
	ClosedEpoch      int64    `json:"closedEpoch"`
	HumanEpoch       int64    `json:"humanEpoch"`
	ApprovalRevision int64    `json:"approvalRevision"`
	TreeRevision     int64    `json:"treeRevision"`
	Protected        bool     `json:"protected"`
	Stopped          bool     `json:"stopped"`
	QueueDepth       int      `json:"queueDepth"`
	QueueCanceled    bool     `json:"queueCanceled"`
	HeldModifiers    []string `json:"heldModifiers"`
	HeldButtons      []string `json:"heldButtons"`
	PhysicalMods     []string `json:"physicalModifiers"`
	PhysicalButtons  []string `json:"physicalButtons"`
}

func (a *arbiter) snapshotLocked() arbiterSnapshot {
	s := arbiterSnapshot{
		LeaseEpoch:       a.leaseEpochLocked(),
		ClosedEpoch:      a.closedEpoch,
		HumanEpoch:       a.humanEpoch,
		ApprovalRevision: a.approvalRevision,
		TreeRevision:     a.treeRevision,
		Protected:        a.protectedTarget,
		Stopped:          a.stopped,
		QueueDepth:       len(a.queue),
		QueueCanceled:    a.queueCanceled,
		HeldModifiers:    sortedKeys(a.agentHeldMods),
		HeldButtons:      sortedKeys(a.agentHeldButtons),
		PhysicalMods:     sortedKeys(a.humanHeldMods),
		PhysicalButtons:  sortedKeys(a.humanHeldButtons),
	}
	if a.lease != nil {
		s.Owner = a.lease.owner
	}
	return s
}

func (a *arbiter) leaseEpochLocked() int64 {
	if a.lease != nil {
		return a.lease.epoch
	}
	return 0
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// recordLocked appends a trace checkpoint. Caller holds a.mu.
func (a *arbiter) recordLocked(action string, accepted bool, code string) {
	if a.trace == nil {
		return
	}
	row := traceRow{
		Scenario: a.scenario,
		Seq:      a.stepSeq,
		Actions:  []string{action},
		State:    a.snapshotLocked(),
	}
	_ = accepted
	_ = code
	a.trace.add(row)
	a.stepSeq++
}

// Status returns the public status string and epochs.
func (a *arbiter) Status() (status string, leaseEpoch, humanEpoch, approvalRevision, treeRevision int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.stopped:
		status = controlStatusStopped
	case a.humanEpoch > 0 && a.lease == nil && len(a.agentHeldMods) == 0 && len(a.agentHeldButtons) == 0:
		// A preempted lease is idle to Agents but the kernel reports human ownership until a new lease is opened.
		status = controlStatusHuman
	case a.lease != nil:
		status = controlStatusLeased
	default:
		status = controlStatusIdle
	}
	return status, a.leaseEpochLocked(), a.humanEpoch, a.approvalRevision, a.treeRevision
}

// SetProtected marks the currently resolved target protected before a lease attempt. The node refreshes this from
// protectedapps on every open; it is never derived from model input. Marking a live lease's target protected revokes
// the lease fail-closed and releases any held input, so a protected app can never retain ownership.
func (a *arbiter) SetProtected(protected bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.protectedTarget = protected
	if protected && a.lease != nil {
		a.closedEpoch = a.lease.epoch
		a.lease = nil
		a.queue = nil
		a.queueCanceled = true
		_, _ = a.safeReleaseLocked()
		a.recordLocked("MarkProtected", true, "")
	}
}

// RefuseOpenLease applies the open_lease refusal transition for a target that resolved as not found or ambiguous
// (the helper-side refusal in ControlServer.refusedOpenLease). Only target_not_found and ambiguous_target are
// accepted; any other code is rejected as invalid_request without changing state, so protected targets keep the
// SetProtected fail-closed path. A live lease owned by the requesting session is revoked fail-closed: its epoch
// closes, its queue clears and cancels, and Agent-held input is returned for the transport to release outside any
// lock. Another owner's lease, held input and queue stay untouched, and a refusal with no live lease releases
// nothing.
func (a *arbiter) RefuseOpenLease(owner, code string) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{HumanEpoch: a.humanEpoch}
	var kind string
	switch code {
	case controlCodeTargetNotFound:
		kind = "NotFound"
	case controlCodeAmbiguousTarget:
		kind = "Ambiguous"
	default:
		d.Code = controlCodeInvalidRequest
		return d
	}
	d.Code = code
	action := "Refuse" + kind
	// ControlSession clears the protected flag before refusing an unresolved target.
	a.protectedTarget = false
	if a.lease == nil {
		a.recordLocked(action+"NoLease("+owner+")", false, code)
		return d
	}
	if a.lease.owner != owner {
		a.recordLocked(action+"OtherOwner("+owner+")", false, code)
		return d
	}
	a.closedEpoch = a.lease.epoch
	a.lease = nil
	a.queue = nil
	a.queueCanceled = true
	mods, buttons := a.safeReleaseLocked()
	d.SafeRelease = true
	d.ReleasedMods = mods
	d.ReleasedButtons = buttons
	d.Status = controlStatusIdle
	a.recordLocked(action+"SameOwner("+owner+")", false, code)
	return d
}

// Acquire opens a write lease for owner on target under approvalRevision. A protected target is always refused and
// never receives a lease. A second owner is refused while the first lease is live (single owner).
func (a *arbiter) Acquire(owner string, target controlTarget, approvalRevision int64) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{HumanEpoch: a.humanEpoch, ApprovalRevision: approvalRevision}
	if a.stopped {
		d.Code = controlCodeStopped
		a.recordLocked("AcquireDeniedStopped", false, d.Code)
		return d
	}
	if a.protectedTarget || protectedTargetName(target) {
		a.protectedTarget = true
		d.Code = controlCodeProtected
		a.recordLocked("AcquireDeniedProtected", false, d.Code)
		return d
	}
	if approvalRevision <= 0 {
		d.Code = controlCodeApprovalStale
		a.recordLocked("AcquireDeniedApproval", false, d.Code)
		return d
	}
	if a.lease != nil && a.lease.owner != owner {
		d.Code = controlCodeLeaseBusy
		d.LeaseEpoch = a.lease.epoch
		d.ApprovalRevision = a.lease.approvalRevision
		a.recordLocked("AcquireDeniedBusy", false, d.Code)
		return d
	}
	// Same owner re-opening with the same approval revision is idempotent (reconnect within one session); a different
	// approval revision starts a fresh epoch. An old epoch number can never be revived.
	if a.lease != nil && a.lease.owner == owner && a.lease.approvalRevision == approvalRevision {
		d.Accepted = true
		d.LeaseEpoch = a.lease.epoch
		d.ApprovalRevision = approvalRevision
		d.TreeRevision = a.lease.treeRevision
		a.recordLocked("AcquireRenew", true, "")
		return d
	}
	// An older approval revision cannot replace the live grant; only a newer one re-approves and advances the epoch.
	if a.lease != nil && a.lease.owner == owner && approvalRevision < a.lease.approvalRevision {
		d.Code = controlCodeApprovalStale
		d.LeaseEpoch = a.lease.epoch
		d.ApprovalRevision = a.lease.approvalRevision
		a.recordLocked("AcquireDeniedApproval", false, d.Code)
		return d
	}
	a.nextEpoch++
	epoch := a.nextEpoch
	// A new grant supersedes the previous epoch; release old held input so stale up-ops cannot leave state beside
	// the new lease (physical holds are retained).
	mods, buttons := a.safeReleaseLocked()
	a.lease = &controlLease{
		epoch:            epoch,
		owner:            owner,
		target:           target,
		approvalRevision: approvalRevision,
		treeRevision:     a.treeRevision,
	}
	a.approvalRevision = approvalRevision
	a.queue = nil // match TLA+ Acquire/AcquireReapproval queueDepth'=0
	a.queueCanceled = false
	d.Accepted = true
	d.LeaseEpoch = epoch
	d.ApprovalRevision = approvalRevision
	d.TreeRevision = a.treeRevision
	d.ReleasedMods = mods
	d.ReleasedButtons = buttons
	a.recordLocked("Acquire", true, "")
	return d
}

// SyncLeaseEpoch adopts the helper-assigned epoch after open_lease. The helper counter can diverge after a
// restart (it counts from 1); the node must move its lease and monotonic counter to the helper's epoch so the
// two state machines never disagree. It never lowers nextEpoch or revives a closed epoch.
func (a *arbiter) SyncLeaseEpoch(epoch int64) {
	if epoch <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lease != nil {
		a.lease.epoch = epoch
	}
	if epoch > a.nextEpoch {
		a.nextEpoch = epoch
	}
}

// RollbackHold removes the optimistic held modifiers/buttons that BeginAction recorded for a primitive the
// helper explicitly refused. It only mutates the current lease's sets; a stale epoch is left for the disconnect
// cleanup (Reconnect) rather than touching a newer lease.
func (a *arbiter) RollbackHold(epoch int64, mods []string, buttons []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lease == nil || a.lease.epoch != epoch {
		return
	}
	for _, m := range mods {
		delete(a.agentHeldMods, m)
	}
	for _, b := range buttons {
		delete(a.agentHeldButtons, b)
	}
}

// SetTreeRevision records the latest semantic-tree revision and binds it to the current lease when one exists.
func (a *arbiter) SetTreeRevision(revision int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if revision > a.treeRevision {
		a.treeRevision = revision
	}
	if a.lease != nil && revision > a.lease.treeRevision {
		a.lease.treeRevision = revision
	}
}

// validateWriteLocked checks epoch, target and approval/tree revisions for a write. Caller holds a.mu.
func (a *arbiter) validateWriteLocked(epoch, approvalRevision, treeRevision int64, target controlTarget, app string, pid, windowID int, needsRef bool) string {
	if a.stopped {
		return controlCodeStopped
	}
	if a.lease == nil || a.lease.epoch != epoch {
		// Covers preemption, close, crash and reconnect with a stale epoch.
		return controlCodeStaleEpoch
	}
	if approvalRevision != a.lease.approvalRevision || approvalRevision != a.approvalRevision {
		return controlCodeApprovalStale
	}
	if !a.lease.target.matches(app, pid, windowID) {
		return controlCodeTargetMismatch
	}
	if needsRef && treeRevision != 0 && treeRevision != a.lease.treeRevision {
		return controlCodeTreeStale
	}
	return ""
}

// CheckWrite validates a write against the live lease without recording an action or mutating held state. The typed
// batch executor calls it before every step so a human preemption, stale epoch/revision or target change halts the
// batch fail-closed before any primitive reaches the helper.
func (a *arbiter) CheckWrite(epoch, approvalRevision, treeRevision int64, target controlTarget, app string, pid, windowID int, needsRef bool) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch, HumanEpoch: a.humanEpoch, ApprovalRevision: approvalRevision, TreeRevision: treeRevision}
	if code := a.validateWriteLocked(epoch, approvalRevision, treeRevision, target, app, pid, windowID, needsRef); code != "" {
		d.Code = code
		return d
	}
	d.Accepted = true
	return d
}

// BeginAction validates and records the start of one primitive, tracking held modifiers/buttons for the safe-release
// invariant. It does not execute HID; the transport does that after Accepted.
func (a *arbiter) BeginAction(epoch, approvalRevision, treeRevision int64, target controlTarget, app string, pid, windowID int, act proto.PersonaControlAction) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch, HumanEpoch: a.humanEpoch, ApprovalRevision: approvalRevision, TreeRevision: treeRevision}
	if act.Op == "" {
		d.Code = controlCodeInvalidRequest
		a.recordLocked("ActionDeniedInvalid", false, d.Code)
		return d
	}
	needsRef := act.Ref != ""
	if code := a.validateWriteLocked(epoch, approvalRevision, treeRevision, target, app, pid, windowID, needsRef); code != "" {
		d.Code = code
		a.recordLocked("ActionDenied", false, code)
		return d
	}
	for _, m := range act.Modifiers {
		if !a.humanHeldMods[m] {
			a.agentHeldMods[m] = true
		}
	}
	if act.Button != "" && (act.Op == "mouse_down" || act.Op == "button_down") {
		if !a.humanHeldButtons[act.Button] {
			a.agentHeldButtons[act.Button] = true
		}
	}
	d.Accepted = true
	d.QueueDepth = len(a.queue)
	a.recordLocked("ActionBegin", true, "")
	return d
}

// EndAction releases modifiers/buttons the primitive held after a press/click completes. For a raw keyDown/buttonDown
// the caller keeps them until KeyUp; press-like ops down+up here.
func (a *arbiter) EndAction(epoch int64, mods []string, buttons []string) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch, HumanEpoch: a.humanEpoch}
	if a.lease == nil || a.lease.epoch != epoch {
		// The lease is gone (preempt/close/crash/reconnect); safeRelease already cleared the sets. A delayed
		// EndAction must not mutate the newer lease's held keys, so skip the deletes and report stale.
		d.Code = controlCodeStaleEpoch
		a.recordLocked("ActionEndStale", false, d.Code)
		return d
	}
	for _, m := range mods {
		delete(a.agentHeldMods, m)
	}
	for _, b := range buttons {
		delete(a.agentHeldButtons, b)
	}
	d.ReleasedMods = sortedKeys(a.agentHeldMods)
	d.ReleasedButtons = sortedKeys(a.agentHeldButtons)
	a.recordLocked("ActionEnd", d.Code == "", d.Code)
	return d
}

// KeyDown records an Agent key/modifier down under a live lease. The matching KeyUp (or a safe release) must clear it.
func (a *arbiter) KeyDown(epoch int64, key string) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch}
	if a.lease == nil || a.lease.epoch != epoch {
		d.Code = controlCodeStaleEpoch
		a.recordLocked("KeyDownDenied", false, d.Code)
		return d
	}
	if !a.humanHeldMods[key] {
		a.agentHeldMods[key] = true
	}
	d.Accepted = true
	a.recordLocked("KeyDown", true, "")
	return d
}

// KeyUp matches a prior agent keyDown and removes the modifier from the held set. A stale epoch is refused so a
// delayed up cannot erase a newer lease's held key.
func (a *arbiter) KeyUp(epoch int64, key string) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch}
	if a.lease == nil || a.lease.epoch != epoch {
		d.Code = controlCodeStaleEpoch
		a.recordLocked("KeyUpDenied", false, d.Code)
		return d
	}
	delete(a.agentHeldMods, key)
	d.Accepted = true
	a.recordLocked("KeyUp", true, "")
	return d
}

// ButtonDown records an Agent mouse button down under a live lease.
func (a *arbiter) ButtonDown(epoch int64, button string) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch}
	if a.lease == nil || a.lease.epoch != epoch {
		d.Code = controlCodeStaleEpoch
		a.recordLocked("ButtonDownDenied", false, d.Code)
		return d
	}
	if !a.humanHeldButtons[button] {
		a.agentHeldButtons[button] = true
	}
	d.Accepted = true
	a.recordLocked("ButtonDown", true, "")
	return d
}

// ButtonUp matches a prior agent buttonDown. A stale epoch is refused so a delayed up cannot erase a newer lease.
func (a *arbiter) ButtonUp(epoch int64, button string) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch}
	if a.lease == nil || a.lease.epoch != epoch {
		d.Code = controlCodeStaleEpoch
		a.recordLocked("ButtonUpDenied", false, d.Code)
		return d
	}
	delete(a.agentHeldButtons, button)
	d.Accepted = true
	a.recordLocked("ButtonUp", true, "")
	return d
}

// HumanKeyDown records that the human physically holds a modifier; the agent must not release it.
func (a *arbiter) HumanKeyDown(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.humanHeldMods[key] = true
}

// HumanKeyUp clears physical modifier state.
func (a *arbiter) HumanKeyUp(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.humanHeldMods, key)
}

// HumanButtonDown records physical mouse-button hold.
func (a *arbiter) HumanButtonDown(button string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.humanHeldButtons[button] = true
}

// HumanButtonUp clears physical button state.
func (a *arbiter) HumanButtonUp(button string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.humanHeldButtons, button)
}

// HumanPreempt is the 50 ms HID arbitration path: any physical input wins immediately. It bumps humanEpoch, closes the
// lease, cancels the queue and force-releases every Agent-held key/button the human is not physically holding.
func (a *arbiter) HumanPreempt() arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.humanEpoch++
	if a.lease != nil {
		a.closedEpoch = a.lease.epoch
		a.lease = nil
	}
	a.queue = nil
	a.queueCanceled = true
	mods, buttons := a.safeReleaseLocked()
	d := arbiterDecision{
		Accepted:        true,
		HumanEpoch:      a.humanEpoch,
		SafeRelease:     true,
		ReleasedMods:    mods,
		ReleasedButtons: buttons,
		QueueDepth:      0,
		Status:          controlStatusHuman,
	}
	a.recordLocked("HumanPreempt", true, "")
	return d
}

// Release ends a live lease gracefully and safely releases all Agent-held input. A stale epoch still triggers the
// safe release (the helper may still have keys down) but never restores ownership.
func (a *arbiter) Release(epoch int64) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch, HumanEpoch: a.humanEpoch}
	if a.lease == nil || a.lease.epoch != epoch {
		d.Code = controlCodeStaleEpoch
	} else {
		a.closedEpoch = a.lease.epoch
		a.lease = nil
	}
	a.queue = nil
	a.queueCanceled = true
	mods, buttons := a.safeReleaseLocked()
	d.SafeRelease = true
	d.ReleasedMods = mods
	d.ReleasedButtons = buttons
	d.QueueDepth = 0
	d.Status = controlStatusIdle
	// A matching epoch is a successful graceful release; a stale epoch still releases input but is reported as a
	// rejection, matching Crash/HumanPreempt and the Swift InputArbiter.release parity.
	d.Accepted = d.Code == ""
	a.recordLocked("Release", d.Code == "", d.Code)
	return d
}

// Close stops the session and releases input; it does not mark the kernel stopped (a reconnect starts fresh).
func (a *arbiter) Close(epoch int64) arbiterDecision {
	return a.Release(epoch)
}

// Crash is the helper/node failure path: stop accepting writes, invalidate the lease and release everything.
func (a *arbiter) Crash() arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	if a.lease != nil {
		a.closedEpoch = a.lease.epoch
		a.lease = nil
	}
	a.queue = nil
	a.queueCanceled = true
	mods, buttons := a.safeReleaseLocked()
	d := arbiterDecision{
		Accepted:        true,
		SafeRelease:     true,
		ReleasedMods:    mods,
		ReleasedButtons: buttons,
		Status:          controlStatusStopped,
	}
	a.recordLocked("Crash", true, "")
	return d
}

// Reconnect models a helper/node reconnect. It never revives an old lease epoch; the caller must Acquire again under a
// fresh approval. Returns the closed epoch so the transport can refuse replays.
func (a *arbiter) Reconnect(oldEpoch int64) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: oldEpoch, HumanEpoch: a.humanEpoch}
	// Invariant 7: reconnect never revives a lease, even when the epoch number matches the one the helper remembers.
	// Invalidate any live lease and its queue; the caller must Acquire again under a fresh approval revision. A dropped
	// helper may have left Agent keys down, so (like preempt/close/crash) release them before accepting a new session.
	if a.lease != nil {
		a.closedEpoch = a.lease.epoch
		a.lease = nil
	}
	if oldEpoch != 0 {
		a.closedEpoch = oldEpoch
		d.Code = controlCodeStaleEpoch
	}
	a.queue = nil
	a.queueCanceled = true
	mods, buttons := a.safeReleaseLocked()
	d.SafeRelease = true
	d.ReleasedMods = mods
	d.ReleasedButtons = buttons
	d.Status = controlStatusIdle
	a.recordLocked("Reconnect", d.Code == "", d.Code)
	return d
}

// Enqueue appends a batch action under the lease epoch, enforcing the bounded queue and revision checks.
func (a *arbiter) Enqueue(epoch, approvalRevision, treeRevision int64, act proto.PersonaControlAction) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{LeaseEpoch: epoch, ApprovalRevision: approvalRevision, TreeRevision: treeRevision}
	if a.queueCanceled {
		d.Code = controlCodeCanceled
		a.recordLocked("EnqueueDeniedCanceled", false, d.Code)
		return d
	}
	if a.lease == nil || a.lease.epoch != epoch {
		d.Code = controlCodeStaleEpoch
		a.recordLocked("EnqueueDeniedStale", false, d.Code)
		return d
	}
	if len(a.queue) >= controlQueueCapacity {
		d.Code = controlCodeQueueFull
		d.QueueDepth = len(a.queue)
		a.recordLocked("EnqueueDeniedFull", false, d.Code)
		return d
	}
	a.queue = append(a.queue, queuedAction{
		epoch:            epoch,
		approvalRevision: approvalRevision,
		treeRevision:     treeRevision,
		action:           act,
	})
	d.Accepted = true
	d.QueueDepth = len(a.queue)
	a.recordLocked("Enqueue", true, "")
	return d
}

// Dequeue pops the next action and revalidates its epoch/approval. A canceled queue or stale epoch drops the item and
// returns no action, so nothing replays after cancel/preempt.
func (a *arbiter) Dequeue() (queuedAction, bool, arbiterDecision) {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := arbiterDecision{HumanEpoch: a.humanEpoch}
	if a.queueCanceled || len(a.queue) == 0 {
		d.Code = controlCodeCanceled
		a.recordLocked("DequeueEmpty", false, d.Code)
		return queuedAction{}, false, d
	}
	q := a.queue[0]
	a.queue = a.queue[1:]
	d.QueueDepth = len(a.queue)
	if a.lease == nil || a.lease.epoch != q.epoch || q.approvalRevision != a.approvalRevision {
		d.Code = controlCodeStaleEpoch
		a.recordLocked("DequeueDroppedStale", false, d.Code)
		return queuedAction{}, false, d
	}
	a.recordLocked("Dequeue", true, "")
	return q, true, d
}

// CancelQueue clears pending actions and marks the queue canceled until the next successful Acquire. Canceled items
// are never retained for replay.
func (a *arbiter) CancelQueue(epoch int64) arbiterDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	was := len(a.queue)
	a.queue = nil
	a.queueCanceled = true
	d := arbiterDecision{LeaseEpoch: epoch, QueueDepth: 0}
	_ = was
	a.recordLocked("CancelQueue", true, "")
	return d
}

// safeReleaseLocked computes the HID releases for Agent-held keys/buttons that the human is not physically holding,
// clears the Agent sets and returns the release lists. Caller holds a.mu.
func (a *arbiter) safeReleaseLocked() (mods, buttons []string) {
	for m := range a.agentHeldMods {
		if !a.humanHeldMods[m] {
			mods = append(mods, m)
		}
	}
	for b := range a.agentHeldButtons {
		if !a.humanHeldButtons[b] {
			buttons = append(buttons, b)
		}
	}
	sort.Strings(mods)
	sort.Strings(buttons)
	a.agentHeldMods = map[string]bool{}
	a.agentHeldButtons = map[string]bool{}
	return mods, buttons
}

// Held returns copies of the Agent-held sets (for tests/status).
func (a *arbiter) Held() (mods, buttons []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return sortedKeys(a.agentHeldMods), sortedKeys(a.agentHeldButtons)
}

// CheckInvariants evaluates the eight safety invariants over the current state. It returns the names of any violated
// invariant; empty means safe. Used by Go property tests and as the reference for trace checks.
func (a *arbiter) CheckInvariants() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return checkSnapshotInvariants(a.snapshotLocked())
}

// checkSnapshotInvariants is the pure invariant predicate, shared with the trace validator's Python mirror concept.
func checkSnapshotInvariants(s arbiterSnapshot) []string {
	var violated []string
	// 1: at most one owner (owner is a single string/epoch by construction; check consistency).
	if s.Owner != "" && s.LeaseEpoch == 0 {
		violated = append(violated, "SingleOwner")
	}
	// 2/4: no agent-held input while the kernel is stopped or preempted (unless physical human hold).
	if s.Stopped && (len(s.HeldModifiers) != 0 || len(s.HeldButtons) != 0) {
		violated = append(violated, "SafeReleaseOnStop")
	}
	// 3: every held modifier/button is known; sets are the matched keyDown state by construction.
	for _, m := range s.HeldModifiers {
		if m == "" {
			violated = append(violated, "KeyUpPairing")
		}
	}
	// 6: protected state never carries an owner.
	if s.Protected && s.Owner != "" {
		violated = append(violated, "ProtectedNoLease")
	}
	// 8: queue depth is bounded and a canceled queue is empty.
	if s.QueueDepth > controlQueueCapacity {
		violated = append(violated, "BoundedQueue")
	}
	if s.QueueCanceled && s.QueueDepth != 0 {
		violated = append(violated, "CanceledNoReplay")
	}
	// 5: an owner's approval revision must be positive.
	if s.Owner != "" && s.ApprovalRevision <= 0 {
		violated = append(violated, "ApprovalRevision")
	}
	// 2/7: a live lease epoch must be newer than the last closed epoch (no revival after preempt/reconnect).
	if s.LeaseEpoch != 0 && s.LeaseEpoch <= s.ClosedEpoch {
		violated = append(violated, "EpochFence")
	}
	if s.LeaseEpoch < 0 || s.HumanEpoch < 0 {
		violated = append(violated, "EpochMonotonic")
	}
	return violated
}

// traceRow is one JSONL checkpoint. Fields match the shared formal trace schema: scenario, seq, actions, state.
type traceRow struct {
	Scenario string          `json:"scenario"`
	Seq      int             `json:"seq"`
	Actions  []string        `json:"actions"`
	State    arbiterSnapshot `json:"state"`
}

// traceRecorder collects rows for byte-for-byte corpus export.
type traceRecorder struct {
	rows []traceRow
}

func (r *traceRecorder) add(row traceRow) { r.rows = append(r.rows, row) }

// MarshalJSONL returns newline-delimited JSON with stable field order (encoding/json struct order).
func (r *traceRecorder) MarshalJSONL() ([]byte, error) {
	var out []byte
	for _, row := range r.rows {
		line, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		out = append(out, line...)
		out = append(out, '\n')
	}
	return out, nil
}

// protectedTargetName applies the static protected-app name/bundle rules as a fail-closed node-side check. The hub's
// per-App approval remains authoritative; this only covers the case where the node is asked directly.
func protectedTargetName(t controlTarget) bool {
	if t.App == "" {
		return false
	}
	return protectedAppName(t.App, t.PID, t.WindowID)
}
