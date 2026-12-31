package proto

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Computer is a Mac the assistant may operate through Cua Driver (the built-in plugin cua, docs/extensions/computer-use.md). In
// proto.Machine only while the plugin is on, and only for a Mac. Enabled: the user turned it on for this machine; the
// rest is what the node found when last asked (computer.status), and only for an enabled one.
type Computer struct {
	Enabled   bool   `json:"enabled"`
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
	// Daemon: Cua Driver's daemon (CuaDriver.app) runs; nothing works without it.
	Daemon bool `json:"daemon"`
	// Accessibility, ScreenRecording: the daemon's macOS permissions, granted | missing | unknown.
	Accessibility   string `json:"accessibility,omitempty"`
	ScreenRecording string `json:"screen_recording,omitempty"`
	// Desktop: active (this user's desktop is on screen) | locked (its screen is locked) | away (logged out, or another
	// user is on the console). Cua Driver needs it active.
	Desktop string `json:"desktop,omitempty"`
	// ScreenSharing: macOS's Screen Sharing answers on 127.0.0.1:5900, so the app can show this Mac's live screen
	// (docs/extensions/computer-use.md "Live view"). Not needed to operate it.
	ScreenSharing bool `json:"screen_sharing"`
	// Displays: this Mac's displays as arranged in System Settings, read with ScreenSharing (only while it answers).
	// The app lays them onto the Screen Sharing picture to offer one display at a time.
	Displays []Display `json:"displays,omitempty"`
	// NoAutoLock: "Don't auto-lock while the extension is on" is on for this Mac (the hub's, from the plugin's settings).
	NoAutoLock bool `json:"no_auto_lock,omitempty"`
	// ScreenX264: x264 is on for this Mac's live screen (the hub's, from the plugin's screen_x264; #8859): screen.dial
	// asks for it, and the helper uses the user's ffmpeg on a direct LAN route. ScreenVideo.X264 says whether there is one.
	ScreenX264 bool `json:"screen_x264,omitempty"`
	// Backend is which driver this status is for: "cua" (Cua Driver) or "lcu" (amontlabs/lcu). Empty from a hub that
	// only knows Cua Driver.
	Backend string `json:"backend,omitempty"`
	// ChatGPT: the official ChatGPT desktop app is installed. LCU needs it for the runtime; Cua Driver does not.
	ChatGPT bool `json:"chatgpt,omitempty"`
	// Ready: all of the above in place. Note says what is missing and what to do, in Chinese for the app.
	Ready   bool      `json:"ready"`
	Note    string    `json:"note,omitempty"`
	Checked time.Time `json:"checked,omitzero"`
	// Job: installing Cua Driver or asking for its permissions from the app (computer.install / computer.grant),
	// the one running or the last one since the node started.
	Job *ComputerJob `json:"job,omitempty"`
	// ScreenVideo: this Mac can carry the live screen as a hardware video channel next to RFB (#3954,
	// docs/extensions/computer-use.md "Live screen video"). Absent from a node without Persona Screen, or an old node,
	// so an old app simply keeps showing RFB.
	ScreenVideo *ScreenVideo `json:"screen_video,omitempty"`
	// ScreenInput: this Mac's node takes the live screen's pixel scroll records out of the RFB stream for Persona Input
	// (#7775, docs/extensions/computer-use.md "Pixel scrolling"). Absent from an old node or one without the helper: the
	// phone then scrolls by wheel notches only, and never sends a record.
	ScreenInput *ScreenInput `json:"screen_input,omitempty"`
	// PhoneScreen: this Mac's Persona Input can show one window on a portrait virtual display shaped like the phone
	// (#9314, docs/extensions/computer-use.md "Phone Screen"). Absent from an old node or helper: the app offers no Phone
	// Screen mode.
	PhoneScreen *PhoneScreen `json:"phone_screen,omitempty"`
	// PersonaControl: the first-party native control kernel (persona_native backend), when this node can serve it.
	// Absent from an old node or one whose Persona Input helper does not speak control_protocol_version 1; the hub then
	// keeps the cua/lcu path. Optional and additive, so old clients ignore it.
	PersonaControl *PersonaControlStatus `json:"persona_control,omitempty"`
}

// PersonaControlStatus is the first-party persona_native control backend's capability and arbiter state. It is
// produced by the node and is always optional: an older node omits it and the hub falls back to cua/lcu.
type PersonaControlStatus struct {
	// Available: the installed Persona Input helper speaks control_protocol_version 1 and has the permissions it needs.
	Available bool `json:"available,omitempty"`
	// Backend is always "persona_native" for this status.
	Backend string `json:"backend,omitempty"`
	// ProtocolVersion is the control protocol version (1 for the first versioned contract).
	ProtocolVersion int `json:"protocol_version,omitempty"`
	// Accessibility: granted | missing | unknown for the Persona Input helper's AX/HID permission.
	Accessibility string `json:"accessibility,omitempty"`
	// Arbiter is the current single-writer state: idle | leased | human | stopped.
	Arbiter string `json:"arbiter,omitempty"`
	// LeaseEpoch: the monotonic writer lease epoch; 0 means no Agent owns the input.
	LeaseEpoch int64 `json:"lease_epoch,omitempty"`
	// HumanEpoch: the monotonic physical-input epoch; every human event invalidates older Agent epochs.
	HumanEpoch int64 `json:"human_epoch,omitempty"`
	// TreeRevision: the last semantic-tree revision the kernel read.
	TreeRevision int64 `json:"tree_revision,omitempty"`
	// ApprovalRevision: the per-App approval revision the current lease was granted against.
	ApprovalRevision int64 `json:"approval_revision,omitempty"`
	// ProtectedApp says the frontmost/target app is protected and can never receive a write lease.
	ProtectedApp bool `json:"protected_app,omitempty"`
	// DiffSupported reports whether the helper can return an observation image for the frame tracker. PR1
	// Persona Input carries no screen frames; the hub must not claim dirty-rect diffs for this backend.
	DiffSupported bool `json:"diff_supported,omitempty"`
	// LastError is a short, non-secret reason the last control op was refused.
	LastError string `json:"last_error,omitempty"`
}

// PersonaControlRequest is one first-party control operation sent through computer.call on the persona_native
// backend. Every field is optional except Op; the node validates target app/pid/window, tree_revision, lease epoch and
// approval revision before acting. Unknown fields are ignored by old nodes, which answer "unknown method" and let the
// hub fall back to cua/lcu.
type PersonaControlRequest struct {
	Session string `json:"session,omitempty"`
	// Op: status | open_lease | tree | act | batch | preempt | release | close.
	Op       string `json:"op"`
	App      string `json:"app,omitempty"`
	PID      int    `json:"pid,omitempty"`
	WindowID int    `json:"window_id,omitempty"`
	// TreeRevision must match the kernel's current tree for refs to resolve.
	TreeRevision int64 `json:"tree_revision,omitempty"`
	// ApprovalRevision is the per-App approval revision this batch was authorized under.
	ApprovalRevision int64 `json:"approval_revision,omitempty"`
	// LeaseEpoch identifies the lease the action belongs to; a stale epoch is rejected after preemption/reconnect.
	LeaseEpoch int64 `json:"lease_epoch,omitempty"`
	// MinEpoch is the lower bound of the epoch the node expects the helper to assign on (re)open. It lets a
	// restarted helper (whose counter starts at 1) align to the node's monotonic epoch instead of reusing old ones.
	// Ignored by older helpers; additive and optional.
	MinEpoch int64 `json:"min_epoch,omitempty"`
	// HumanEpoch is the last human epoch the caller observed; the node rejects calls newer than its own view only when
	// the caller's epoch is stale relative to a preemption.
	HumanEpoch int64                  `json:"human_epoch,omitempty"`
	Ref        string                 `json:"ref,omitempty"`
	Action     *PersonaControlAction  `json:"action,omitempty"`
	Actions    []PersonaControlAction `json:"actions,omitempty"`
	// Batch is the typed, statically validated ControlBatch DSL (persona_batch_v1). When set on op "batch", the
	// node executes these bounded steps instead of Actions; legacy Actions callers are unchanged.
	Batch *ControlBatch `json:"batch,omitempty"`
	// WaitMS bounds how long a batch waits for a state change/assertion; 0 uses the kernel default.
	WaitMS int `json:"wait_ms,omitempty"`
	// Diff asks the kernel to run the same frame-tracker dirty-rect pipeline as computer.call on the optional
	// observation screenshot returned by the helper.
	Diff bool `json:"diff,omitempty"`
	// Reason is a non-secret human-readable reason for preempt/release, used in logs only.
	Reason string `json:"reason,omitempty"`
}

// PersonaControlAction is one typed batch primitive. The DSL is deliberately narrow: no arbitrary script runtime in
// PR1; each op maps directly to a Persona Input HID/AX primitive. Text values are never logged; secrets arrive through
// the existing zero-plaintext fill ticket (ComputerSecretFill) rather than this field.
type PersonaControlAction struct {
	// Op: click | double_click | right_click | fill | press | scroll | focus | wait.
	Op string `json:"op"`
	// Ref is a stable element reference from the semantic tree; empty means coordinates/global key.
	Ref string `json:"ref,omitempty"`
	X   int    `json:"x,omitempty"`
	Y   int    `json:"y,omitempty"`
	// Text is for fill; callers must not put approved secrets here (use the fill ticket).
	Text string `json:"text,omitempty"`
	// Key is a named key (e.g. "return", "tab", "escape", "cmd+c").
	Key string `json:"key,omitempty"`
	// Button: left | right | middle.
	Button string `json:"button,omitempty"`
	// Modifiers held for the action: cmd | option | shift | ctrl.
	Modifiers []string `json:"modifiers,omitempty"`
	// Direction for scroll: up | down | left | right.
	Direction string `json:"direction,omitempty"`
	// Amount is scroll amount in points/notches.
	Amount int `json:"amount,omitempty"`
}

// ControlBatch is the typed, bounded batch DSL (persona_batch_v1, BATCH-DSL-GAP-002). It is the stable primary
// contract for multi-step control: no arbitrary scripting runtime, no loops, no expressions. Every execution binds
// approval_revision, lease_epoch and tree_revision; a step that fails halts the batch fail-closed unless the next
// step is a bounded recover step. The node validates the batch statically before executing any primitive.
type ControlBatch struct {
	// ApprovalRevision is the per-App approval revision the lease was granted under. Required (> 0).
	ApprovalRevision int64 `json:"approval_revision"`
	// LeaseEpoch is the single-writer lease epoch the batch belongs to. Required (> 0).
	LeaseEpoch int64 `json:"lease_epoch"`
	// TreeRevision is the semantic-tree revision element refs were read from. Required (> 0).
	TreeRevision int64 `json:"tree_revision"`
	// TotalTimeoutMS bounds the whole batch. Required (1..ControlBatchMaxTotalTimeoutMS).
	TotalTimeoutMS int `json:"total_timeout_ms"`
	// Steps are the bounded typed steps (1..ControlBatchMaxSteps).
	Steps []ControlBatchStep `json:"steps"`
}

// ControlBatch step kinds and limits. The limits are static and enforced by ControlBatch.Validate.
const (
	ControlBatchKindFind    ControlBatchStepKind = "find"
	ControlBatchKindAct     ControlBatchStepKind = "act"
	ControlBatchKindWait    ControlBatchStepKind = "wait"
	ControlBatchKindAssert  ControlBatchStepKind = "assert"
	ControlBatchKindRecover ControlBatchStepKind = "recover"

	ControlBatchMaxSteps          = 32
	ControlBatchMaxStepTimeoutMS  = 60000
	ControlBatchMaxTotalTimeoutMS = 120000

	ControlBatchStatusOK      ControlBatchStepStatus = "ok"
	ControlBatchStatusFailed  ControlBatchStepStatus = "failed"
	ControlBatchStatusSkipped ControlBatchStepStatus = "skipped"
)

// ControlBatchStepID is a non-secret stable step label (wire "id").
type ControlBatchStepID string

// ControlBatchTraceID identifies the source trace a candidate batch was distilled from.
type ControlBatchTraceID string

// ControlBatchStepKind is the closed set of typed batch step kinds (wire "kind").
type ControlBatchStepKind string

// ControlBatchStepStatus is the closed set of deterministic per-step receipt statuses (wire "status").
type ControlBatchStepStatus string

// ControlBatchElementRole is the accessibility element role a batch target lookup filters on (wire "role").
type ControlBatchElementRole string

// ControlBatchStep is one typed step. Kind selects the allowed fields; unknown kinds and mismatched fields are
// rejected fail-closed by Validate.
type ControlBatchStep struct {
	// Kind: find | act | wait | assert | recover.
	Kind ControlBatchStepKind `json:"kind"`
	// ID is an optional stable, non-secret step label echoed in the receipt and usable as a find binding.
	ID ControlBatchStepID `json:"id,omitempty"`
	// TimeoutMS bounds this step. 0 uses the remaining batch budget; wait and recover require > 0.
	TimeoutMS int `json:"timeout_ms,omitempty"`
	// Target lookup fields (find, and the element a wait/assert step refers to). Ref may be "$<find-step-id>" to use
	// a ref bound by an earlier find step.
	Ref   string                  `json:"ref,omitempty"`
	Query string                  `json:"query,omitempty"`
	Role  ControlBatchElementRole `json:"role,omitempty"`
	Title string                  `json:"title,omitempty"`
	// Action is the bounded primitive for an act step (click, double_click, right_click, fill, press, scroll, focus).
	Action *PersonaControlAction `json:"action,omitempty"`
	// Condition is the wait condition: element_exists | element_enabled | element_focused | tree_revision_changed.
	Condition string `json:"condition,omitempty"`
	// Assertion is the assert predicate: exists | absent | enabled | disabled | focused | unfocused | title_equals |
	// title_contains.
	Assertion string `json:"assertion,omitempty"`
	// Expected is the expected title text for title_equals/title_contains.
	Expected string `json:"expected,omitempty"`
	// Fallback is the single bounded deterministic fallback step for a recover step (kind find/act/wait/assert, never
	// another recover). It runs at most once when the immediately preceding step fails.
	Fallback *ControlBatchStep `json:"fallback,omitempty"`
}

// ControlBatchStepReceipt is the deterministic receipt for one batch step. ElapsedMS is measured by the node;
// TreeRevision and LeaseEpoch are the last authoritative values observed when the step finished.
type ControlBatchStepReceipt struct {
	Index        int                    `json:"index"`
	ID           ControlBatchStepID     `json:"id,omitempty"`
	Kind         ControlBatchStepKind   `json:"kind"`
	Status       ControlBatchStepStatus `json:"status"`
	Code         string                 `json:"code,omitempty"`
	Reason       string                 `json:"reason,omitempty"`
	ElapsedMS    int64                  `json:"elapsed_ms"`
	TreeRevision int64                  `json:"tree_revision,omitempty"`
	LeaseEpoch   int64                  `json:"lease_epoch,omitempty"`
	ResolvedRef  string                 `json:"resolved_ref,omitempty"`
	RecoverUsed  bool                   `json:"recover_used,omitempty"`
}

// ControlBatchReceipt is the structured result of one ControlBatch execution: per-step receipts plus the terminal
// state. Halted is true when the batch stopped fail-closed (human preemption, protected app, timeout, refusal).
type ControlBatchReceipt struct {
	OK               bool                      `json:"ok"`
	Steps            []ControlBatchStepReceipt `json:"steps,omitempty"`
	Executed         int                       `json:"executed"`
	Halted           bool                      `json:"halted,omitempty"`
	Code             string                    `json:"code,omitempty"`
	Reason           string                    `json:"reason,omitempty"`
	LeaseEpoch       int64                     `json:"lease_epoch,omitempty"`
	HumanEpoch       int64                     `json:"human_epoch,omitempty"`
	ApprovalRevision int64                     `json:"approval_revision,omitempty"`
	TreeRevision     int64                     `json:"tree_revision,omitempty"`
	ElapsedMS        int64                     `json:"elapsed_ms,omitempty"`
}

// ControlBatch candidate skill distillation governance. Distillation is read-only and never saves or promotes a
// reusable template on its own: promotion requires explicit owner approval and passes the redaction/protected-app
// checks.
const (
	ControlBatchApprovalNone     = "none"
	ControlBatchApprovalPending  = "pending"
	ControlBatchApprovalApproved = "approved"
)

// ControlBatchCandidate is a read-only candidate reusable batch distilled from a successful trace. It carries no
// raw secrets or credentials and can never target a protected app; saving or promoting it requires explicit owner
// approval (Promote).
type ControlBatchCandidate struct {
	Batch                 ControlBatch        `json:"batch"`
	TargetApp             string              `json:"target_app"`
	SourceTraceID         ControlBatchTraceID `json:"source_trace_id,omitempty"`
	Redacted              bool                `json:"redacted"`
	ReadOnly              bool                `json:"read_only"`
	Approval              string              `json:"approval,omitempty"`
	OwnerApprovalRevision int64               `json:"owner_approval_revision,omitempty"`
	ApprovedBy            string              `json:"approved_by,omitempty"`
}

// NewControlBatchCandidate distills a read-only, redacted, unapproved candidate from a batch. It never mutates the
// batch and never approves or promotes it.
func NewControlBatchCandidate(batch ControlBatch, targetApp, sourceTraceID string) ControlBatchCandidate {
	return ControlBatchCandidate{
		Batch:         batch,
		TargetApp:     targetApp,
		SourceTraceID: ControlBatchTraceID(sourceTraceID),
		Redacted:      true,
		ReadOnly:      true,
		Approval:      ControlBatchApprovalNone,
	}
}

// Validate enforces the governance boundary for a candidate: read-only, redacted, a valid batch, an allowed target
// app (never protected), no raw secrets/credentials, and no protected-app target. isProtected may be nil in pure
// contract tests; production callers pass the node's protected-app predicate.
func (c ControlBatchCandidate) Validate(isProtected func(app string) bool) error {
	if !c.ReadOnly {
		return errors.New("candidate distillation is read-only")
	}
	if !c.Redacted {
		return errors.New("candidate must be redacted")
	}
	app := strings.TrimSpace(c.TargetApp)
	if app == "" {
		return errors.New("candidate target_app is required")
	}
	if isProtected != nil && isProtected(app) {
		return errors.New("protected app cannot be a batch candidate target")
	}
	if err := c.Batch.Validate(); err != nil {
		return err
	}
	for i, step := range c.Batch.Steps {
		if err := validateControlBatchCandidateStep(step, i); err != nil {
			return err
		}
	}
	return nil
}

// ValidateForPromotion additionally requires explicit human/owner approval before saving or promoting a reusable
// batch template.
func (c ControlBatchCandidate) ValidateForPromotion(isProtected func(app string) bool) error {
	if err := c.Validate(isProtected); err != nil {
		return err
	}
	if c.Approval != ControlBatchApprovalApproved || c.OwnerApprovalRevision <= 0 || strings.TrimSpace(c.ApprovedBy) == "" {
		return errors.New("explicit owner approval is required before saving or promoting a reusable batch template")
	}
	return nil
}

// Promote records explicit owner approval on a candidate and validates it for promotion. It refuses empty approvers
// or non-positive approval revisions; it never auto-approves.
func (c ControlBatchCandidate) Promote(approvedBy string, approvalRevision int64, isProtected func(app string) bool) (ControlBatchCandidate, error) {
	approvedBy = strings.TrimSpace(approvedBy)
	if approvedBy == "" || approvalRevision <= 0 {
		return ControlBatchCandidate{}, errors.New("promotion requires explicit owner approval")
	}
	out := c
	out.Approval = ControlBatchApprovalApproved
	out.ApprovedBy = approvedBy
	out.OwnerApprovalRevision = approvalRevision
	if err := out.ValidateForPromotion(isProtected); err != nil {
		return ControlBatchCandidate{}, err
	}
	return out, nil
}

var controlBatchActOps = map[string]bool{
	"click": true, "double_click": true, "right_click": true,
	"fill": true, "press": true, "scroll": true, "focus": true,
}

// Validate statically checks the batch contract before any step executes: bounded step count and timeouts, required
// non-empty parameters per kind, known kinds only (fail-closed), bound revisions, and recover placement/depth.
func (b ControlBatch) Validate() error {
	if b.ApprovalRevision <= 0 {
		return errors.New("approval_revision must be > 0")
	}
	if b.LeaseEpoch <= 0 {
		return errors.New("lease_epoch must be > 0")
	}
	if b.TreeRevision <= 0 {
		return errors.New("tree_revision must be > 0")
	}
	if b.TotalTimeoutMS <= 0 || b.TotalTimeoutMS > ControlBatchMaxTotalTimeoutMS {
		return fmt.Errorf("total_timeout_ms must be 1..%d", ControlBatchMaxTotalTimeoutMS)
	}
	if len(b.Steps) == 0 || len(b.Steps) > ControlBatchMaxSteps {
		return fmt.Errorf("steps count must be 1..%d", ControlBatchMaxSteps)
	}
	seenIDs := map[ControlBatchStepID]bool{}
	sumTimeouts := 0
	for i, step := range b.Steps {
		if step.TimeoutMS < 0 || step.TimeoutMS > ControlBatchMaxStepTimeoutMS {
			return fmt.Errorf("step %d: timeout_ms must be 0..%d", i, ControlBatchMaxStepTimeoutMS)
		}
		if step.TimeoutMS > 0 {
			sumTimeouts += step.TimeoutMS
		}
		if step.ID != "" {
			if seenIDs[step.ID] {
				return fmt.Errorf("step %d: duplicate id %q", i, string(step.ID))
			}
			seenIDs[step.ID] = true
		}
		if step.Kind == ControlBatchKindRecover {
			if i == 0 {
				return fmt.Errorf("step %d: recover must follow a step", i)
			}
			if b.Steps[i-1].Kind == ControlBatchKindRecover {
				return fmt.Errorf("step %d: recover cannot follow recover", i)
			}
			if step.TimeoutMS <= 0 {
				return fmt.Errorf("step %d: recover requires timeout_ms > 0", i)
			}
		}
		if err := validateControlBatchStep(step, i, false); err != nil {
			return err
		}
	}
	if sumTimeouts > b.TotalTimeoutMS {
		return fmt.Errorf("sum of step timeouts %d exceeds total_timeout_ms %d", sumTimeouts, b.TotalTimeoutMS)
	}
	return nil
}

func validateControlBatchStep(step ControlBatchStep, index int, fallback bool) error {
	if step.TimeoutMS < 0 || step.TimeoutMS > ControlBatchMaxStepTimeoutMS {
		return fmt.Errorf("step %d: timeout_ms must be 0..%d", index, ControlBatchMaxStepTimeoutMS)
	}
	if fallback && step.Kind == ControlBatchKindRecover {
		return fmt.Errorf("step %d: recover cannot nest another recover", index)
	}
	switch step.Kind {
	case ControlBatchKindFind:
		if step.Action != nil || step.Condition != "" || step.Assertion != "" || step.Expected != "" || step.Fallback != nil {
			return fmt.Errorf("step %d: find accepts only target fields", index)
		}
		if !controlBatchHasTarget(step) {
			return fmt.Errorf("step %d: find requires ref, query, role or title", index)
		}
	case ControlBatchKindAct:
		if step.Ref != "" || step.Query != "" || step.Role != "" || step.Title != "" || step.Condition != "" ||
			step.Assertion != "" || step.Expected != "" || step.Fallback != nil {
			return fmt.Errorf("step %d: act accepts only action", index)
		}
		if step.Action == nil {
			return fmt.Errorf("step %d: act requires action", index)
		}
		if err := validateControlBatchAction(step.Action); err != nil {
			return fmt.Errorf("step %d: %w", index, err)
		}
	case ControlBatchKindWait:
		if step.Action != nil || step.Assertion != "" || step.Expected != "" || step.Fallback != nil {
			return fmt.Errorf("step %d: wait accepts only condition and target fields", index)
		}
		if step.TimeoutMS <= 0 {
			return fmt.Errorf("step %d: wait requires timeout_ms > 0", index)
		}
		switch step.Condition {
		case "element_exists", "element_enabled", "element_focused":
			if !controlBatchHasTarget(step) {
				return fmt.Errorf("step %d: wait %s requires ref, query, role or title", index, step.Condition)
			}
		case "tree_revision_changed":
		default:
			return fmt.Errorf("step %d: unknown wait condition %q", index, step.Condition)
		}
	case ControlBatchKindAssert:
		if step.Action != nil || step.Condition != "" || step.Fallback != nil {
			return fmt.Errorf("step %d: assert accepts only assertion, expected and target fields", index)
		}
		switch step.Assertion {
		case "exists", "absent", "enabled", "disabled", "focused", "unfocused":
		case "title_equals", "title_contains":
			if strings.TrimSpace(step.Expected) == "" {
				return fmt.Errorf("step %d: assert %s requires expected", index, step.Assertion)
			}
		default:
			return fmt.Errorf("step %d: unknown assert assertion %q", index, step.Assertion)
		}
		if !controlBatchHasTarget(step) {
			return fmt.Errorf("step %d: assert requires ref, query, role or title", index)
		}
	case ControlBatchKindRecover:
		if step.Action != nil || step.Ref != "" || step.Query != "" || step.Role != "" || step.Title != "" ||
			step.Condition != "" || step.Assertion != "" || step.Expected != "" {
			return fmt.Errorf("step %d: recover accepts only timeout_ms and fallback", index)
		}
		if step.Fallback == nil {
			return fmt.Errorf("step %d: recover requires fallback", index)
		}
		if err := validateControlBatchStep(*step.Fallback, index, true); err != nil {
			return fmt.Errorf("step %d fallback: %w", index, err)
		}
	default:
		return fmt.Errorf("step %d: unknown kind %q", index, step.Kind)
	}
	return nil
}

func controlBatchHasTarget(step ControlBatchStep) bool {
	return strings.TrimSpace(step.Ref) != "" || strings.TrimSpace(step.Query) != "" ||
		strings.TrimSpace(string(step.Role)) != "" || strings.TrimSpace(step.Title) != ""
}

func validateControlBatchAction(a *PersonaControlAction) error {
	if a == nil {
		return errors.New("action is required")
	}
	if !controlBatchActOps[a.Op] {
		return fmt.Errorf("unsupported action op %q", a.Op)
	}
	switch a.Button {
	case "", "left", "right", "middle":
	default:
		return fmt.Errorf("unsupported button %q", a.Button)
	}
	for _, m := range a.Modifiers {
		switch m {
		case "cmd", "option", "shift", "ctrl":
		default:
			return fmt.Errorf("unsupported modifier %q", m)
		}
	}
	switch a.Op {
	case "click", "double_click", "right_click":
		if strings.TrimSpace(a.Ref) == "" && (a.X == 0 || a.Y == 0) {
			return fmt.Errorf("%s requires ref or x and y", a.Op)
		}
		if a.Text != "" || a.Key != "" || a.Direction != "" || a.Amount != 0 {
			return fmt.Errorf("%s accepts only ref, x, y, button and modifiers", a.Op)
		}
	case "fill":
		if strings.TrimSpace(a.Ref) == "" {
			return errors.New("fill requires ref")
		}
		if a.Key != "" || a.Direction != "" || a.Amount != 0 {
			return errors.New("fill accepts only ref, text and modifiers")
		}
	case "press":
		if strings.TrimSpace(a.Key) == "" {
			return errors.New("press requires key")
		}
		if a.Ref != "" || a.Text != "" || a.Direction != "" || a.Amount != 0 {
			return errors.New("press accepts only key and modifiers")
		}
	case "scroll":
		switch a.Direction {
		case "up", "down", "left", "right":
		default:
			return errors.New("scroll requires direction up, down, left or right")
		}
		if a.Amount <= 0 || a.Amount > 1000 {
			return errors.New("scroll requires amount 1..1000")
		}
		if a.Ref != "" || a.Text != "" || a.Key != "" {
			return errors.New("scroll accepts only direction, amount and modifiers")
		}
	case "focus":
		if strings.TrimSpace(a.Ref) == "" && (a.X == 0 || a.Y == 0) {
			return errors.New("focus requires ref or x and y")
		}
		if a.Text != "" || a.Key != "" || a.Direction != "" || a.Amount != 0 {
			return errors.New("focus accepts only ref, x, y and modifiers")
		}
	}
	return nil
}

func validateControlBatchCandidateStep(step ControlBatchStep, index int) error {
	if step.Action != nil {
		if step.Action.Op == "fill" && step.Action.Text != "" {
			return fmt.Errorf("step %d: candidate must not carry raw secret or credential text in fill actions", index)
		}
		for _, field := range []string{step.Action.Ref, step.Action.Key, step.Action.Text, step.Action.Direction} {
			if containsCredentialLike(field) {
				return fmt.Errorf("step %d: candidate contains credential-like text", index)
			}
		}
	}
	for _, field := range []string{string(step.ID), step.Query, string(step.Role), step.Title, step.Expected} {
		if containsCredentialLike(field) {
			return fmt.Errorf("step %d: candidate contains credential-like text", index)
		}
	}
	if step.Fallback != nil {
		return validateControlBatchCandidateStep(*step.Fallback, index)
	}
	return nil
}

func containsCredentialLike(s string) bool {
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	for _, marker := range []string{"-----begin", "bearer ", "authorization:", "password=", "passwd=", "secret=", "token=", "api_key=", "apikey="} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	for _, prefix := range []string{"sk-", "ghp_", "gho_", "github_pat_", "akia"} {
		if strings.HasPrefix(lower, prefix) || strings.Contains(lower, " "+prefix) {
			return true
		}
	}
	return false
}

// PersonaControlElement is one interactive node in the compact semantic tree. Secure fields (passwords, secret boxes)
// carry no value and are flagged Secure; the kernel never includes their contents.
type PersonaControlElement struct {
	Ref        string   `json:"ref"`
	Role       string   `json:"role"`
	Title      string   `json:"title,omitempty"`
	Identifier string   `json:"identifier,omitempty"`
	Help       string   `json:"help,omitempty"`
	Enabled    bool     `json:"enabled,omitempty"`
	Focused    bool     `json:"focused,omitempty"`
	Secure     bool     `json:"secure,omitempty"`
	X          int      `json:"x,omitempty"`
	Y          int      `json:"y,omitempty"`
	Width      int      `json:"width,omitempty"`
	Height     int      `json:"height,omitempty"`
	Children   []string `json:"children,omitempty"`
}

// PersonaControlTree is the trimmed interactive semantic tree for one target window plus a revision and stable refs.
// Removed/Changed carry refs the model had in the previous revision, enabling dirty-diff updates without resending
// the whole tree.
type PersonaControlTree struct {
	App      string                  `json:"app,omitempty"`
	PID      int                     `json:"pid,omitempty"`
	WindowID int                     `json:"window_id,omitempty"`
	Revision int64                   `json:"revision"`
	RootRef  string                  `json:"root_ref,omitempty"`
	Elements []PersonaControlElement `json:"elements,omitempty"`
	Removed  []string                `json:"removed,omitempty"`
	Changed  []string                `json:"changed,omitempty"`
}

// PersonaControlResult is the node's answer to one control op. Rejected carries a stable Code and a non-secret reason;
// the caller must not replay a rejected batch automatically.
type PersonaControlResult struct {
	OK     bool                  `json:"ok"`
	Op     string                `json:"op,omitempty"`
	Code   string                `json:"code,omitempty"`
	Reason string                `json:"reason,omitempty"`
	Tree   *PersonaControlTree   `json:"tree,omitempty"`
	Status *PersonaControlStatus `json:"status,omitempty"`
	// Batch is the structured per-step receipt for a typed ControlBatch execution (persona_batch_v1).
	Batch *ControlBatchReceipt `json:"batch,omitempty"`
	// Epoch fields echo the kernel's authoritative state after the op.
	LeaseEpoch       int64 `json:"lease_epoch,omitempty"`
	HumanEpoch       int64 `json:"human_epoch,omitempty"`
	ApprovalRevision int64 `json:"approval_revision,omitempty"`
	TreeRevision     int64 `json:"tree_revision,omitempty"`
	// Accepted is the number of batch primitives executed before any refusal.
	Accepted int `json:"accepted,omitempty"`
	// SafeReleased lists keys/buttons the arbiter force-released after preempt/close/crash.
	ReleasedModifiers []string `json:"released_modifiers,omitempty"`
	ReleasedButtons   []string `json:"released_buttons,omitempty"`
	SafeReleased      bool     `json:"safe_released,omitempty"`
	QueueDepth        int      `json:"queue_depth,omitempty"`
	// Optional observation frame processed through the same screenshot_diff tracker as computer.call.
	Image      *Image     `json:"image,omitempty"`
	Unchanged  bool       `json:"unchanged,omitempty"`
	DirtyRect  *ImageRect `json:"dirty_rect,omitempty"`
	FullWidth  int        `json:"full_width,omitempty"`
	FullHeight int        `json:"full_height,omitempty"`
}

// PhoneScreen is what a Mac can do for the live screen's Phone Screen mode (#9314): Version, the node's screen.phone
// request set; Permission, Persona Input's Accessibility (moving windows): granted | missing. The app offers the mode
// while it is granted and says how to allow it otherwise.
type PhoneScreen struct {
	Version    int    `json:"version"`
	Permission string `json:"permission,omitempty"`
}

// ScreenInput is what a Mac can do for pixel scrolling (#7775): Persona Input is installed and the node reads scroll
// records (Version, the record's version it reads). The phone sends records only while Permission is granted; before
// that it says hello on its first two-finger scroll, and the node asks macOS once for this helper version (Asked).
type ScreenInput struct {
	Version int `json:"version"`
	// Permission: Accessibility (posting events) for Persona Input, granted | missing | unknown.
	Permission string `json:"permission,omitempty"`
	// Asked: macOS was asked for this helper version's permission, so Persona Input is in System Settings' list.
	Asked bool `json:"asked,omitempty"`
}

// ScreenVideo is what a Mac can do for the iOS live-screen hardware video channel (#3954): the capture-and-encode
// helper Persona Screen is present and, when the app opens video, the node binds it to the signed-in RFB stream. The
// app opens video only when this is present and the permission is granted; otherwise it stays on RFB. Produced on a
// real Mac by the node (the helper's presence and its Screen Recording permission); absent means RFB only.
type ScreenVideo struct {
	// Version: the wire protocol version the helper speaks (design-3954.protocol.md). 0 or absent: no video.
	Version int `json:"version"`
	// Codecs the helper can encode, in preference order: "hevc", "h264".
	Codecs []string `json:"codecs,omitempty"`
	// Permission: Screen Recording for Persona Screen, granted | missing | unknown. "missing" keeps the phone on RFB
	// and offers to allow again; only input on that Mac answers macOS's question.
	Permission string `json:"permission,omitempty"`
	// Asked: the node has asked macOS for this helper version's grant (once, when an app that plays the video first
	// signed in to the live screen without it), so Persona Screen is in System Settings' Screen & System Audio
	// Recording list. While Permission is missing and Asked is false, macOS's alert is about to show on the Mac.
	Asked bool `json:"asked,omitempty"`
	// X264: the ffmpeg with libx264 the user installed on this Mac, as the node found and tested it ("ffmpeg 9.0.2"),
	// so x264 can be turned on for this Mac (docs/extensions/computer-use.md "x264 on a direct LAN (#8859)").
	// Absent: none found, or not tested yet.
	X264 string `json:"x264,omitempty"`
	// Helper: the helper binary behind the channel; absent when none is installed or its origin is unknown.
	Helper *ScreenVideoHelper `json:"helper,omitempty"`
}

// ScreenVideoHelper identifies the helper binary behind the video channel.
type ScreenVideoHelper struct {
	// Version: the helper's own version (the second field of its `version` line).
	Version string `json:"version,omitempty"`
	// SHA256: of the installed binary.
	SHA256 string `json:"sha256,omitempty"`
	// Managed: who owns the binary: "hub" (installed by screen.helper_install) or "external" (the one
	// PERSONA_SCREEN_HELPER names, which the hub never replaces).
	Managed string `json:"managed,omitempty"`
}

// Browser is a Mac's ego lite, the agent browser the assistant may drive (the built-in plugin ego,
// docs/plans/plan-ego-browser.md). In proto.Machine only while the plugin is on, and only for a Mac; Enabled: the user turned
// it on for this machine. The rest is what the node found when last asked (browser.status).
type Browser struct {
	Enabled bool `json:"enabled"`
	// Installed: /Applications/ego lite.app is there; Version, its version.
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
	// SetUp: its first-run setup is done (it registers ego-browser and records it in its Local State); Imported: that
	// setup imported another browser's data (sign-ins, cookies…).
	SetUp    bool `json:"set_up"`
	Imported bool `json:"imported"`
	// Analytics: Chromium's usage statistics, on | off | unknown.
	Analytics string `json:"analytics,omitempty"`
	// Desktop: active (this user's desktop is on screen) | locked (its screen is locked) | away (logged out, or another
	// user is on the console, e.g. the login window). macOS ego lite needs a logged-in desktop; empty on Linux CDP or
	// older nodes.
	Desktop string `json:"desktop,omitempty"`
	// Ready: a read-only call through ego-browser worked a moment ago. Note: what is missing, in Chinese for the app.
	Ready bool   `json:"ready"`
	Note  string `json:"note,omitempty"`
	// Backend is the browser driver: empty for macOS ego lite, or "cdp" for local loopback Chromium CDP on Linux.
	Backend string `json:"backend,omitempty"`
	// ScreenPath is the hub's screen takeover route (e.g. "/screen/<mid>") when desktop VNC is available on Linux.
	ScreenPath    string       `json:"screen_path,omitempty"`
	ScreenSharing bool         `json:"screen_sharing"`
	Displays      []Display    `json:"displays,omitempty"` // as in Computer
	Job           *ComputerJob `json:"job,omitempty"`
	Checked       time.Time    `json:"checked,omitzero"`
	// ScreenVideo: as in Computer (#3954). A Mac the plugin ego is on for shares the same live screen and helper.
	ScreenVideo *ScreenVideo `json:"screen_video,omitempty"`
	// ScreenInput: as in Computer (#7775).
	ScreenInput *ScreenInput `json:"screen_input,omitempty"`
	// PhoneScreen: as in Computer (#9314).
	PhoneScreen *PhoneScreen `json:"phone_screen,omitempty"`
}

// MacBrowserDesktop reports the macOS desktop state ("active", "locked", "away", or "") for a computer's browser.
// It prefers Browser.Desktop when present and falls back to Computer.Desktop for older nodes. Non-macOS computers,
// Linux CDP browsers, and machines without browser status return "".
func MacBrowserDesktop(goos string, b *Browser, c *Computer) string {
	if goos != "darwin" || b == nil || b.Backend == "cdp" {
		return ""
	}
	if b.Desktop != "" {
		return b.Desktop
	}
	if c != nil {
		return c.Desktop
	}
	return ""
}

// Display is one of a Mac's displays: its frame in points in the global display space (origin at the top-left corner
// of the main display, the one with the menu bar; y grows down), as System Settings › Displays arranges them. ID is
// macOS's display number. Names are left out: they are the monitors' models, not needed to tell them apart.
type Display struct {
	ID     int  `json:"id"`
	X      int  `json:"x"`
	Y      int  `json:"y"`
	Width  int  `json:"width"`
	Height int  `json:"height"`
	Main   bool `json:"main,omitempty"`
	// Scale: the display's pixels per point (2 for Retina, #9314). macOS's Screen Sharing draws each display at its own
	// pixels, so with mixed scales the app needs it to find a display on the framebuffer. 0 from an older node.
	Scale float64 `json:"scale,omitempty"`
}

// BrowserCookie is one cookie imported into ego lite's default profile (hub → node browser.cookies.import, #1304). The
// client parses the file the user picked (cookies.txt or an extension's JSON) into these; the hub passes them on and
// keeps nothing. Expires is Unix seconds, 0 for a session cookie; HostOnly: Domain is the host itself (no leading dot).
type BrowserCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path,omitempty"`
	Expires  float64 `json:"expires,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	HTTPOnly bool    `json:"http_only,omitempty"`
	SameSite string  `json:"same_site,omitempty"` // Strict | Lax | None
	HostOnly bool    `json:"host_only,omitempty"`
}

// BrowserCookieSite is a site with cookies in ego lite's profile (browser.cookies.list): never a value or a name.
type BrowserCookieSite struct {
	Domain  string    `json:"domain"` // the registrable part shown to the user: example.com for .example.com and www.example.com
	Count   int       `json:"count"`
	Expires time.Time `json:"expires,omitzero"` // the latest, zero when all are session cookies
}

// BrowserCookies answers browser.cookies.*: the sites now (after an import or a clear), and what was done.
type BrowserCookies struct {
	Sites    []BrowserCookieSite `json:"sites"`
	Imported int                 `json:"imported,omitempty"`
	Skipped  int                 `json:"skipped,omitempty"` // expired or malformed
	Removed  int                 `json:"removed,omitempty"`
}

// BrowserCookieExport answers browser.cookies.export for cross-machine sync: only cookies for requested sites.
type BrowserCookieExport struct {
	Cookies []BrowserCookie `json:"cookies"`
}

// ComputerJob is one install or grant the node runs in the background (docs/extensions/computer-use.md "One-tap installation").
type ComputerJob struct {
	Kind  string `json:"kind"`  // install | grant | open
	State string `json:"state"` // running | done | failed | cancelled
	// Step: what it does now, in Chinese for the app; Error: why it failed (the installer's last lines).
	Step  string `json:"step,omitempty"`
	Error string `json:"error,omitempty"`
	// Code and Device are an iPhone job's (#8199). Code: while it runs, what it waits for from the person at the phone
	// (trust_pending: tap Trust and enter the passcode; locked: unlock it); once failed, why (trust_pending,
	// pairing_rejected, timeout, …). Device: the iPhone it is for.
	Code    string    `json:"code,omitempty"`
	Device  string    `json:"device,omitempty"`
	Started time.Time `json:"started"`
}

// ImageRect is a pixel rectangle inside a full screenshot (origin at the top-left corner).
type ImageRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// ComputerWindowCandidate is one process's best window when an app has multiple processes and the caller must choose.
type ComputerWindowCandidate struct {
	PID          int    `json:"pid"`
	WindowID     int    `json:"window_id"`
	App          string `json:"app"`
	Title        string `json:"title"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	CurrentSpace bool   `json:"on_current_space"`
}

// ComputerInspectAmbiguous is the choice returned in ComputerResult.Ambiguous when computer.inspect finds
// multiple processes for an app and cannot pick one unambiguously.
type ComputerInspectAmbiguous struct {
	Processes  int                       `json:"processes"`
	Candidates []ComputerWindowCandidate `json:"candidates"`
}

// ComputerInspectRequest is the params for computer.inspect (built-in cua inspect, gated by nodeproto.ComputerInspect):
// one node RPC that resolves the window (when app/pid is given), reads its tree/state, and optionally captures and
// diffs or crops the screenshot.
type ComputerInspectRequest struct {
	Session    string     `json:"session"`
	Backend    string     `json:"backend,omitempty"`
	App        string     `json:"app,omitempty"`
	PID        int        `json:"pid,omitempty"`
	WindowID   int        `json:"window_id,omitempty"`
	Query      string     `json:"query,omitempty"`
	Screenshot bool       `json:"screenshot"`
	Diff       bool       `json:"diff,omitempty"`
	ZoomRegion *ImageRect `json:"zoom_region,omitempty"`
	KeepAwake  bool       `json:"keep_awake,omitempty"`
}

// ComputerResult is what one Cua Driver tool answered (node computer.call / computer.inspect): its JSON (Output), or
// Text when it was not JSON, and the screenshot it took, if any (possibly omitted when Unchanged is true, or cropped to
// DirtyRect within FullWidth×FullHeight).
type ComputerResult struct {
	Output     json.RawMessage           `json:"output,omitempty"`
	Text       string                    `json:"text,omitempty"`
	Image      *Image                    `json:"image,omitempty"`
	Unchanged  bool                      `json:"unchanged,omitempty"`
	DirtyRect  *ImageRect                `json:"dirty_rect,omitempty"`
	FullWidth  int                       `json:"full_width,omitempty"`
	FullHeight int                       `json:"full_height,omitempty"`
	PID        int                       `json:"pid,omitempty"`
	WindowID   int                       `json:"window_id,omitempty"`
	Ambiguous  *ComputerInspectAmbiguous `json:"ambiguous,omitempty"`
}
