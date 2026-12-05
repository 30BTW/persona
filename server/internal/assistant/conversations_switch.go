package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// conversations_switch coordinates batches; logical_switch.go remains the only
// engine-transition protocol. A batch is durable before its first operation, so
// a restart can replay the same per-conversation operation without duplicating a
// prepared process. Nothing here sends input or interrupts a running turn.
const conversationSwitchesKey = "assistant.conversation_switches"

var (
	errConversationSwitchBatchNotFound = errors.New("conversation switch batch not found")
	errConversationSwitchInvalid       = errors.New("invalid conversation switch")
)

const (
	conversationSwitchReady     = "ready"
	conversationSwitchQueued    = "queued"
	conversationSwitchSwitching = "switching"
	conversationSwitchSwitched  = "switched"
	conversationSwitchRefused   = "refused"
)

type conversationExecution struct {
	Machine string `json:"machine"`
	// Runtime and Channel with Model and Effort are the spec (docs/assistant/execution-spec.md "Execution identity");
	// Launcher is its alias, or what an item planned before specs names alone.
	Runtime        string `json:"runtime,omitempty"`
	Channel        string `json:"channel,omitempty"`
	Launcher       string `json:"launcher"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
}

type conversationSwitchItem struct {
	Machine        string                `json:"machine"`
	ConversationID string                `json:"conversation_id"`
	ExpectedEpoch  int64                 `json:"expected_epoch"`
	Before         conversationExecution `json:"before"`
	Target         conversationExecution `json:"target"`
	OperationID    string                `json:"operation_id,omitempty"`
	Outcome        string                `json:"outcome"`
	// Phase projects the underlying logical switch operation's phase
	// ("preparing", "prepared", "active", "accepted", "rejected", "in_doubt"),
	// or "accepted"/"rejected" for synchronously settled non-preview items.
	// Omitted on previews and items that have not started an operation yet.
	Phase  string `json:"phase,omitempty"`
	Reason string `json:"reason,omitempty"`
	Code   string `json:"code,omitempty"`
	// FreshSegment explicitly selects a handoff and an empty new segment even when Before and Target are the same
	// execution. It stays on the item so restore_batch_id cannot turn that rotation back into an in-place pick.
	FreshSegment bool `json:"fresh_segment,omitempty"`
	// Level is how it switched (classifySwitch), once it started: a live switch or a resume keeps the epoch, a
	// handoff (and an item saved before levels) begins the next one.
	Level proto.SwitchLevel `json:"level,omitempty"`
	// SummarySource and SummaryFallback report how a handoff switch obtained its continuation summary once the
	// handoff has been built (omitted on live/resume switches, previews, and items before handoff preparation).
	SummarySource   proto.HandoffSummarySource `json:"summary_source,omitempty"`
	SummaryFallback string                     `json:"summary_fallback,omitempty"`

	// Cancel marks a restore of an item whose switch has not activated: it cancels the original operation
	// OperationID instead of starting a switch back. It is saved with its batch before the cancel runs, so a restart
	// finishes it (runConversationSwitchCancel).
	Cancel       bool                  `json:"cancel,omitempty"`
	BlockedInput *db.ConversationInput `json:"blocked_input,omitempty"`
}

type conversationSwitchBatch struct {
	ID        string                   `json:"id"`
	Space     string                   `json:"space,omitempty"`
	RestoreOf string                   `json:"restore_of,omitempty"`
	CreatedAt time.Time                `json:"created_at"`
	Items     []conversationSwitchItem `json:"items"`
	// FirstTurn: an item's switch is done only when the target took its first input, which carries the switch's
	// summary of what went before; an activated item with none pending waits for one instead of being accepted idle.
	// The usage-limit fallback's batches (limit_fallback.go) are made so; a batch someone asks for is not.
	FirstTurn bool `json:"first_turn,omitempty"`
	// Fallback marks a batch that moves a stopped conversation to a backup launcher (limit_fallback.go).
	Fallback *conversationSwitchFallback `json:"fallback,omitempty"`
	// MachineFallback marks a batch automatic cross-machine failover opened (machine_fallback.go).
	MachineFallback *conversationSwitchMachineFallback `json:"machine_fallback,omitempty"`
	// AutoFresh marks a batch automatic idle fresh_segment rotation opened (auto_fresh_segment.go).
	AutoFresh *conversationSwitchAutoFresh `json:"auto_fresh,omitempty"`
}

type conversationSwitchState struct {
	Batches []conversationSwitchBatch `json:"batches,omitempty"`
}

type conversationSwitchReport struct {
	BatchID   string                   `json:"batch_id,omitempty"`
	Preview   bool                     `json:"preview,omitempty"`
	RestoreOf string                   `json:"restore_of,omitempty"`
	Settled   bool                     `json:"settled"`
	Note      string                   `json:"note,omitempty"`
	Items     []conversationSwitchItem `json:"items"`
}

type conversationSwitchBook struct {
	mu        sync.Mutex
	scheduled bool
	idle      bool
	// due: when a usage-limit fallback next needs a look though nothing is under way (its restore); zero: none.
	due       time.Time
	autoFresh segmentrotate.Book
}

// settle records what state leaves to do, with b.mu held: idle when no item is under way and no fallback has its
// continuation to hand over, and when a fallback's restore is due.
func (b *conversationSwitchBook) settle(state conversationSwitchState) {
	b.idle = conversationSwitchStateIdle(state) && !limitFallbackPending(state)
	b.due = limitFallbackDue(state)
}

type conversationsSwitchArgs struct {
	ConversationIDs []string `json:"conversation_ids,omitempty"`
	Machine         string   `json:"machine_id,omitempty"`
	TargetMachine   string   `json:"target_machine_id,omitempty"`
	Runtime         string   `json:"runtime,omitempty"`
	Channel         string   `json:"channel,omitempty"`
	Launcher        string   `json:"launcher,omitempty"`
	Model           string   `json:"model,omitempty"`
	Effort          string   `json:"effort,omitempty"`
	PermissionMode  string   `json:"permission_mode,omitempty"`
	FreshSegment    bool     `json:"fresh_segment,omitempty"`
	Preview         bool     `json:"preview,omitempty"`
	RestoreBatchID  string   `json:"restore_batch_id,omitempty"`
	BatchID         string   `json:"batch_id,omitempty"`

	// space is set only by the MCP caller. Nil is the full-role HTTP scope.
	space *string
	// cancelUnfinished lets restore_batch_id cancel an item whose switch has not activated (#15317). Set for the
	// person's preview and execution; the usage-limit fallback's automatic restore plans as before and never cancels.
	cancelUnfinished bool
}

type conversationSwitchResolver func(ctx context.Context, machine, id string) (proto.Session, error)
type conversationSwitchConfirm func(string) (bool, string, error)

func (a *conversationsSwitchArgs) validate(status bool) error {
	a.Machine = strings.TrimSpace(a.Machine)
	a.TargetMachine = strings.TrimSpace(a.TargetMachine)
	a.Launcher = strings.TrimSpace(a.Launcher)
	a.Runtime, a.Channel = strings.TrimSpace(a.Runtime), strings.TrimSpace(a.Channel)
	a.Model = strings.TrimSpace(a.Model)
	a.Effort = strings.TrimSpace(a.Effort)
	a.PermissionMode = strings.TrimSpace(a.PermissionMode)
	a.RestoreBatchID = strings.TrimSpace(a.RestoreBatchID)
	a.BatchID = strings.TrimSpace(a.BatchID)
	for i := range a.ConversationIDs {
		a.ConversationIDs[i] = strings.TrimSpace(a.ConversationIDs[i])
	}
	if status {
		if a.BatchID == "" || a.RestoreBatchID != "" || len(a.ConversationIDs) != 0 || a.Machine != "" || a.TargetMachine != "" || a.Launcher != "" || a.Runtime != "" || a.Channel != "" || a.Model != "" || a.Effort != "" || a.PermissionMode != "" || a.FreshSegment || a.Preview {
			return errors.New("batch_id alone selects a batch status")
		}
		return nil
	}
	if a.BatchID != "" {
		return errors.New("batch_id is only for status; use restore_batch_id to restore")
	}
	if a.RestoreBatchID != "" {
		if len(a.ConversationIDs) != 0 || a.Machine != "" || a.TargetMachine != "" || a.Launcher != "" || a.Runtime != "" || a.Channel != "" || a.Model != "" || a.Effort != "" || a.PermissionMode != "" {
			return errors.New("restore_batch_id cannot be combined with conversation IDs or a target")
		}
		return nil
	}
	if len(a.ConversationIDs) == 0 || len(a.ConversationIDs) > 50 {
		return errors.New("name 1 to 50 conversation_ids, or use restore_batch_id")
	}
	if a.Launcher == "" && a.Runtime == "" && a.Channel == "" {
		return errors.New("a runtime and channel, or a launcher, is required for a forward switch")
	}
	seen := map[string]bool{}
	for _, id := range a.ConversationIDs {
		if id == "" || len(id) > 256 {
			return errors.New("conversation IDs must be nonempty and at most 256 bytes")
		}
		if seen[id] {
			return fmt.Errorf("conversation %s is named twice", id)
		}
		seen[id] = true
	}
	return nil
}

func (s *Service) loadConversationSwitches(ctx context.Context) (conversationSwitchState, bool, error) {
	var state conversationSwitchState
	if s.store() == nil {
		return state, false, errors.New("no database")
	}
	found, err := s.store().Setting(ctx, conversationSwitchesKey, &state)
	return state, found, err
}

func (s *Service) saveConversationSwitches(ctx context.Context, state conversationSwitchState) error {
	return s.putSetting(ctx, conversationSwitchesKey, state)
}

func conversationSwitchItemsSettled(items []conversationSwitchItem) bool {
	for _, item := range items {
		if item.Outcome == conversationSwitchQueued || item.Outcome == conversationSwitchSwitching || item.Outcome == conversationSwitchReady {
			return false
		}
	}
	return true
}

func conversationSwitchStateIdle(state conversationSwitchState) bool {
	for _, batch := range state.Batches {
		if !conversationSwitchItemsSettled(batch.Items) {
			return false
		}
	}
	return true
}

func conversationExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) conversationExecution {
	if c != nil && c.Epoch > 1 {
		if active, ok := c.Active(); ok {
			route := c.Route(active.ID)
			return conversationExecution{Machine: active.MachineID, Runtime: route.Runtime, Channel: route.Channel, Launcher: active.Launcher, Model: active.Model, Effort: active.Effort, PermissionMode: active.PermissionMode}
		}
	}
	model := row.Model
	if row.RequestedModel != nil {
		model = *row.RequestedModel
	}
	return conversationExecution{Machine: cmp.Or(row.MachineID, machine), Launcher: cmp.Or(row.Launcher, sessionEngineAgent(row)), Model: model, Effort: row.Effort, PermissionMode: row.PermissionMode}
}

func sameConversationExecution(a, b conversationExecution) bool {
	permission := func(v string) string { return cmp.Or(v, "default") }
	// An item planned before specs names no runtime or channel: its launcher alone says what it ran.
	sameSpec := a.Runtime == "" || b.Runtime == "" || a.Runtime == b.Runtime && a.Channel == b.Channel
	return a.Machine == b.Machine && sameSpec && a.Launcher == b.Launcher && a.Model == b.Model && a.Effort == b.Effort && permission(a.PermissionMode) == permission(b.PermissionMode)
}

func conversationSwitchPending(state conversationSwitchState, machine, id string) bool {
	for _, batch := range state.Batches {
		for _, item := range batch.Items {
			if item.Machine == machine && item.ConversationID == id && (item.Outcome == conversationSwitchQueued || item.Outcome == conversationSwitchSwitching || item.Outcome == conversationSwitchReady) {
				return true
			}
		}
	}
	return false
}

func (s *Service) planConversationSwitchItem(ctx context.Context, state conversationSwitchState, st logicalSwitchStore, machine, id string, target conversationExecution, freshSegment bool, require *conversationExecution, resolve conversationSwitchResolver) conversationSwitchItem {
	item := conversationSwitchItem{Machine: machine, ConversationID: id, Target: target, FreshSegment: freshSegment}
	refuse := func(reason string) conversationSwitchItem {
		item.Outcome, item.Reason = conversationSwitchRefused, reason
		return item
	}
	row, err := resolve(ctx, machine, id)
	if err != nil {
		return refuse(err.Error())
	}
	// MCP lookup accepts the same unambiguous prefixes as the other conversation tools.
	// Durable operations always use the resolved public identity, never the prefix.
	machine, id = cmp.Or(row.MachineID, machine), cmp.Or(row.SessionID, id)
	item.Machine, item.ConversationID = machine, id
	if conversationSwitchPending(state, machine, id) {
		return refuse("another batch switch is already queued or running")
	}
	if !row.Assistant || row.PaneID != "" || row.IsDeleted() {
		return refuse("not an available Assistant conversation")
	}
	c, err := st.LogicalConversation(ctx, machine, id)
	if err != nil {
		return refuse(err.Error())
	}
	item.ExpectedEpoch = 1
	if c != nil {
		if c.Deleted || c.MachineID != machine || c.SessionID != id {
			return refuse("not a public Assistant conversation")
		}
		item.ExpectedEpoch = c.Epoch
	}
	item.Before = conversationExecutionNow(machine, row, c)
	item.Target.Machine = cmp.Or(item.Target.Machine, item.Before.Machine)
	if require == nil {
		// advanceLogicalConversation inherits the source permission mode when omitted;
		// record that same effective mode so restore_batch_id's fence matches the prepared segment.
		item.Target.PermissionMode = cmp.Or(item.Target.PermissionMode, item.Before.PermissionMode)
	}
	if c != nil && c.Switch != nil {
		return refuse("another logical switch is still running")
	}
	if require != nil && !s.sameExecutionNow(ctx, item.Before, *require) {
		return refuse("the conversation changed independently; its newer settings were left untouched")
	}
	if s.conversationSwitchBusy(machine, id, row) {
		if freshSegment {
			item.Outcome, item.Code = conversationSwitchRefused, assistantwire.CodeConversationBusy
			item.Reason = logicalRefusal(ctx, "busy").Error()
		} else {
			item.Outcome = conversationSwitchQueued
		}
	} else {
		item.Outcome = conversationSwitchReady
	}
	return item
}

func checkConversationSwitchUnique(items []conversationSwitchItem) error {
	seen := map[string]bool{}
	for _, item := range items {
		key := item.Machine + "\x00" + item.ConversationID
		if seen[key] {
			return fmt.Errorf("%w: conversation %s resolves to the same conversation more than once", errConversationSwitchInvalid, item.ConversationID)
		}
		seen[key] = true
	}
	return nil
}

// planConversationSwitches is read-only. In particular, preview neither
// reconciles old batches nor validates a target by starting a node operation.
func (s *Service) planConversationSwitches(ctx context.Context, state conversationSwitchState, a conversationsSwitchArgs, resolve conversationSwitchResolver) ([]conversationSwitchItem, error) {
	st, ok := s.store().(logicalSwitchStore)
	if !ok {
		return nil, logicalRefusal(ctx, "unavailable")
	}
	if a.RestoreBatchID == "" {
		target := conversationExecution{Machine: a.TargetMachine, Runtime: a.Runtime, Channel: a.Channel, Launcher: a.Launcher, Model: a.Model, Effort: a.Effort, PermissionMode: a.PermissionMode}
		if !proto.IsExternalLauncher(a.Launcher) {
			// The target is a spec: its alias and its empty dimensions are filled once, here, for every item.
			projectMachine := cmp.Or(a.TargetMachine, a.Machine)
			got, err := s.execDecl(ctx).projectSpec(a.Launcher, proto.ExecutionSpec{Runtime: a.Runtime, Channel: a.Channel, Model: a.Model, Effort: a.Effort}, projectMachine)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", errConversationSwitchInvalid, err)
			}
			target.Launcher, target.Runtime, target.Channel, target.Model, target.Effort = got.launcher, got.spec.Runtime, got.spec.Channel, got.spec.Model, got.spec.Effort
		}
		items := make([]conversationSwitchItem, 0, len(a.ConversationIDs))
		for _, id := range a.ConversationIDs {
			items = append(items, s.planConversationSwitchItem(ctx, state, st, a.Machine, id, target, a.FreshSegment, nil, resolve))
		}
		return items, checkConversationSwitchUnique(items)
	}
	var original *conversationSwitchBatch
	for i := range state.Batches {
		if state.Batches[i].ID == a.RestoreBatchID && (a.space == nil || state.Batches[i].Space == *a.space) {
			original = &state.Batches[i]
			break
		}
	}
	if original == nil {
		return nil, errConversationSwitchBatchNotFound
	}
	items := make([]conversationSwitchItem, 0, len(original.Items))
	for _, old := range original.Items {
		if old.Outcome == conversationSwitchSwitching && a.cancelUnfinished {
			items = append(items, s.planConversationSwitchCancel(ctx, st, old, resolve))
			continue
		}
		if old.Outcome != conversationSwitchSwitched {
			items = append(items, conversationSwitchItem{Machine: old.Machine, ConversationID: old.ConversationID, Before: old.Target, Target: old.Before, Outcome: conversationSwitchRefused, Reason: "the original batch item has not completed a switch"})
			continue
		}
		require := old.Target
		if require.PermissionMode == "" {
			require.PermissionMode = old.Before.PermissionMode
		}
		items = append(items, s.planConversationSwitchItem(ctx, state, st, old.Machine, old.ConversationID, old.Before, old.FreshSegment || a.FreshSegment, &require, resolve))
	}
	return items, checkConversationSwitchUnique(items)
}

// planConversationSwitchCancel plans restoring old, whose switch is under way, by cancelling that switch. It is
// read-only. Only a switch that has not activated its target can be cancelled, and only while the conversation is
// still at old's epoch on its saved before-image; anything else is refused as before, and an activated switch is
// restored once it settles.
func (s *Service) planConversationSwitchCancel(ctx context.Context, st logicalSwitchStore, old conversationSwitchItem, resolve conversationSwitchResolver) conversationSwitchItem {
	item := conversationSwitchItem{Machine: old.Machine, ConversationID: old.ConversationID, ExpectedEpoch: old.ExpectedEpoch, Before: old.Before, Target: old.Before, OperationID: old.OperationID}
	refuse := func(reason string) conversationSwitchItem {
		// The same shape as any other unfinished item restore_batch_id refuses.
		return conversationSwitchItem{Machine: old.Machine, ConversationID: old.ConversationID, Before: old.Target, Target: old.Before, Outcome: conversationSwitchRefused, Reason: reason}
	}
	op, err := st.ConversationSwitch(ctx, old.Machine, old.ConversationID, old.OperationID)
	if err != nil {
		return refuse(err.Error())
	}
	c, err := st.LogicalConversation(ctx, old.Machine, old.ConversationID)
	if err != nil {
		return refuse(err.Error())
	}
	if op == nil || op.Phase != "preparing" && op.Phase != "prepared" && op.Phase != "in_doubt" || op.ExpectedEpoch != old.ExpectedEpoch ||
		c == nil || c.Epoch != old.ExpectedEpoch || c.Switch == nil || c.Switch.OperationID != old.OperationID {
		return refuse("the original batch item has not completed a switch")
	}
	if active, ok := c.Active(); !ok || active.ID != op.SourceSegment {
		return refuse("the original batch item has not completed a switch")
	}
	row, err := resolve(ctx, old.Machine, old.ConversationID)
	if err != nil {
		return refuse(err.Error())
	}
	if !s.sameExecutionNow(ctx, conversationExecutionNow(old.Machine, row, c), old.Before) {
		return refuse("the conversation changed independently; its newer settings were left untouched")
	}
	item.Outcome, item.Cancel = conversationSwitchReady, true
	return item
}

// runConversationSwitchCancel finishes the saved cancel of a restore batch's item (Cancel): it cancels the original
// operation, or finds that an earlier pass of this batch did before a crash lost the outcome. The cancel shares the
// conversation's row lock with activation and is fenced by its epoch, so a switch that activated meanwhile is left
// to finish and this item is refused. A lock held for a moment is retried on the next pass.
func (s *Service) runConversationSwitchCancel(ctx context.Context, st logicalSwitchStore, batchID string, item *conversationSwitchItem) bool {
	if item.Outcome != conversationSwitchQueued && item.Outcome != conversationSwitchReady {
		return false
	}
	reason := "cancelled by restore batch " + batchID + "; the conversation kept its original settings"
	cancelled, err := st.CancelConversationSwitch(ctx, item.Machine, item.ConversationID, item.OperationID, item.ExpectedEpoch, reason)
	if errors.Is(err, db.ErrConversationSwitchBusy) {
		return false
	}
	if err == nil && !cancelled {
		op, opErr := st.ConversationSwitch(ctx, item.Machine, item.ConversationID, item.OperationID)
		if opErr != nil {
			s.logf("conversations_switch %s: cancel check: %v", item.OperationID, opErr)
			return false
		}
		cancelled = op != nil && op.Phase == "rejected" && op.Error == reason
	}
	switch {
	case err != nil:
		item.Outcome, item.Phase, item.Reason, item.OperationID = conversationSwitchRefused, "rejected", err.Error(), ""
	case !cancelled:
		item.Outcome, item.Phase, item.Reason, item.OperationID = conversationSwitchRefused, "rejected", "the switch went ahead before it could be cancelled; restore the batch again once it finishes", ""
	default:
		item.Outcome, item.Phase, item.Reason = conversationSwitchSwitched, "accepted", "the unfinished switch was cancelled; the conversation kept its original settings"
		s.afterLogicalSwitchCancel(ctx, st, item.Machine, item.ConversationID)
	}
	return true
}

func actionableConversationSwitchItems(items []conversationSwitchItem) int {
	n := 0
	for _, item := range items {
		if item.Outcome != conversationSwitchRefused {
			n++
		}
	}
	return n
}

func conversationSwitchSummary(items []conversationSwitchItem, a conversationsSwitchArgs) string {
	lines := make([]string, 0, len(items))
	for _, item := range items {
		if item.Outcome != conversationSwitchRefused {
			if item.Target.Machine != "" && item.Target.Machine != item.Machine {
				lines = append(lines, fmt.Sprintf("%s · %s → %s · %s/%s", item.Machine, item.ConversationID, item.Target.Machine, item.Target.Launcher, cmp.Or(item.Target.Model, "launcher default")))
			} else {
				lines = append(lines, fmt.Sprintf("%s · %s → %s/%s", item.Machine, item.ConversationID, item.Target.Launcher, cmp.Or(item.Target.Model, "launcher default")))
			}
		}
	}
	if a.RestoreBatchID != "" {
		return "Restore batch " + a.RestoreBatchID + "\n\n" + strings.Join(lines, "\n")
	}
	return "Switch Assistant conversations\n\n" + strings.Join(lines, "\n")
}

func handoffSummaryMeta(raw json.RawMessage) (proto.HandoffSummarySource, string) {
	if len(raw) == 0 {
		return "", ""
	}
	var meta struct {
		SummarySource   proto.HandoffSummarySource `json:"summary_source,omitempty"`
		SummaryFallback string                     `json:"summary_fallback,omitempty"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return "", ""
	}
	return meta.SummarySource, meta.SummaryFallback
}

func (s *Service) recordConversationSwitchSummary(ctx context.Context, machine, id, operationID string, source proto.HandoffSummarySource, fallback string) {
	if operationID == "" || (source == "" && fallback == "") || s.store() == nil {
		return
	}
	s.conversationSwitches.mu.Lock()
	defer s.conversationSwitches.mu.Unlock()
	if s.conversationSwitches.idle {
		return
	}
	state, found, err := s.loadConversationSwitches(ctx)
	if err != nil || !found {
		return
	}
	changed := false
	for bi := range state.Batches {
		for ii := range state.Batches[bi].Items {
			item := &state.Batches[bi].Items[ii]
			if item.Machine == machine && item.ConversationID == id && item.OperationID == operationID {
				if item.SummarySource != source || item.SummaryFallback != fallback {
					item.SummarySource, item.SummaryFallback = source, fallback
					changed = true
				}
			}
		}
	}
	if changed {
		if err := s.saveConversationSwitches(ctx, state); err != nil {
			s.logf("conversations_switch %s: record summary metadata: %v", operationID, err)
		}
	}
}

func (s *Service) reconcileConversationSwitchItem(ctx context.Context, st logicalSwitchStore, firstTurn bool, item *conversationSwitchItem) (bool, error) {
	op, err := st.ConversationSwitch(ctx, item.Machine, item.ConversationID, item.OperationID)
	if err != nil {
		return false, err
	}
	if op == nil {
		if item.Outcome == conversationSwitchSwitching {
			item.Outcome, item.Phase = conversationSwitchQueued, ""
			return true, nil
		}
		return false, nil
	}
	changed := false
	if item.Phase != op.Phase {
		item.Phase = op.Phase
		changed = true
	}
	if item.SummarySource == "" && item.SummaryFallback == "" {
		if handoff, _, herr := st.ConversationPreparation(ctx, item.Machine, item.ConversationID, item.OperationID); herr == nil && len(handoff) > 0 {
			if source, fallback := handoffSummaryMeta(handoff); source != "" || fallback != "" {
				item.SummarySource, item.SummaryFallback = source, fallback
				changed = true
			}
		}
	}
	switch op.Phase {
	case "accepted":
		if item.Outcome != conversationSwitchSwitched {
			item.Outcome, item.Phase, item.Reason = conversationSwitchSwitched, "accepted", ""
			return true, nil
		}
	case "rejected":
		if item.Outcome != conversationSwitchRefused {
			item.Outcome, item.Phase = conversationSwitchRefused, "rejected"
			item.Reason = cmp.Or(op.Error, "the logical switch was rejected")
			return true, nil
		}
	case "active":
		c, err := st.LogicalConversation(ctx, item.Machine, item.ConversationID)
		if err != nil {
			return changed, err
		}
		blocked := s.logicalBlockedInput(ctx, st, c)
		if blocked != nil {
			item.BlockedInput = blocked
			item.Reason = "blocked_input: " + blocked.ClientMsgID + ": " + blocked.BlockedReason
			return true, nil
		}
		if item.BlockedInput != nil {
			item.BlockedInput, item.Reason = nil, ""
			return true, nil
		}
		if firstTurn {
			// Its first input carries the summary (drainLogicalInput) and settles it as accepted or rejected.
			return changed, nil
		}
		// The no-input check and acceptance share one database lock. A real
		// input arriving concurrently therefore either keeps the original
		// delivery/rollback protocol or is queued after acceptance, never lost
		// between two separate checks.
		accepted, err := st.AcceptIdleConversationSwitch(ctx, item.Machine, item.ConversationID, item.OperationID, item.ExpectedEpoch)
		if err != nil {
			return changed, err
		}
		if accepted {
			item.Outcome, item.Phase, item.Reason = conversationSwitchSwitched, "accepted", ""
			s.logicalChanged()
			return true, nil
		}
	}
	return changed, nil
}

func conversationSwitchBusyError(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeConversationBusy
}

func (s *Service) runConversationSwitchItem(ctx context.Context, st logicalSwitchStore, state *conversationSwitchState, batch *conversationSwitchBatch, item *conversationSwitchItem) bool {
	if item.Cancel {
		return s.runConversationSwitchCancel(ctx, st, batch.ID, item)
	}
	if item.Outcome == conversationSwitchSwitching {
		changed, err := s.reconcileConversationSwitchItem(ctx, st, batch.FirstTurn, item)
		if err != nil {
			s.logf("conversations_switch %s: reconcile: %v", item.OperationID, err)
			return false
		}
		if changed {
			s.historyWake()
		}
		return changed
	}
	if item.Outcome != conversationSwitchQueued && item.Outcome != conversationSwitchReady {
		return false
	}
	// A crash can happen after BeginConversationSwitch and before the settings
	// write. Seeing the stored operation turns this back into reconciliation,
	// never a second logical operation.
	op, err := st.ConversationSwitch(ctx, item.Machine, item.ConversationID, item.OperationID)
	if err != nil {
		s.logf("conversations_switch %s: operation read: %v", item.OperationID, err)
		return false
	}
	if op != nil {
		item.Outcome, item.Phase = conversationSwitchSwitching, op.Phase
		_, reconcileErr := s.reconcileConversationSwitchItem(ctx, st, batch.FirstTurn, item)
		if reconcileErr != nil {
			s.logf("conversations_switch %s: replay reconcile: %v", item.OperationID, reconcileErr)
		}
		return true
	}
	// Reconcile an operation already begun even if the reset passed before its batch was saved.
	if fb := batch.Fallback; fb != nil && !time.Now().Before(batch.limitFallbackDeadline()) {
		item.Outcome, item.Phase = conversationSwitchRefused, "rejected"
		item.Reason = "the usage limit reset before the switch could start"
		if !fb.FailedTurnAt.IsZero() {
			item.Reason = "the switch could not start in the gateway recovery window"
		}
		return true
	}
	automaticRestore := batch.RestoreOf != "" && batch.FirstTurn
	machineFallback := batch.MachineFallback != nil
	row, known := s.session(ctx, item.Machine, item.ConversationID)
	if !known || !row.Assistant || row.PaneID != "" || row.IsDeleted() {
		// Disconnected nodes can lose their cached row before their next snapshot. An explicit deletion is final.
		if automaticRestore && !row.IsDeleted() && s.limitRestoreNodeOffline(ctx, item.Machine) {
			return false
		}
		if machineFallback && !row.IsDeleted() && s.machinePhysicallyOffline(ctx, item.Machine) && s.isFailoverEligibleOffline(ctx, item.Machine, item.ConversationID) {
			row = proto.Session{
				MachineID:      item.Machine,
				SessionID:      item.ConversationID,
				Assistant:      true,
				Launcher:       item.Before.Launcher,
				Model:          item.Before.Model,
				Effort:         item.Before.Effort,
				PermissionMode: item.Before.PermissionMode,
			}
			known = true
		} else {
			item.Outcome, item.Phase, item.Reason = conversationSwitchRefused, "rejected", "the conversation is no longer available"
			return true
		}
	}
	if fb := batch.Fallback; fb != nil && !fb.FailedTurnAt.IsZero() &&
		!s.gatewayFallbackStillStopped(ctx, item.Machine, item.ConversationID, row, fb.FailedTurnAt) {
		item.Outcome, item.Phase, item.Reason = conversationSwitchRefused, "rejected", "the conversation is no longer stopped on this model or gateway failure"
		return true
	}
	c, err := st.LogicalConversation(ctx, item.Machine, item.ConversationID)
	if err != nil {
		s.logf("conversations_switch %s: epoch read: %v", item.OperationID, err)
		return false
	}
	epoch := int64(1)
	if c != nil {
		epoch = c.Epoch
	}
	current := conversationExecutionNow(item.Machine, row, c)
	if epoch != item.ExpectedEpoch || !s.sameExecutionNow(ctx, current, item.Before) || (automaticRestore && !limitFallbackOwnsEpoch(state, batch.RestoreOf, epoch)) {
		item.Outcome, item.Phase, item.Reason = conversationSwitchRefused, "rejected", "the conversation changed independently; its newer settings were left untouched"
		return true
	}
	permission := item.Target.PermissionMode
	if batch.RestoreOf != "" && permission == "" {
		permission = "default"
	}
	target := item.Target
	target.PermissionMode = permission
	if level := s.execDecl(ctx).classifySwitch(current, target); !item.FreshSegment && level != switchHandoff {
		return s.runConversationSwitchInPlace(ctx, item, level)
	}
	item.Level = switchHandoff
	opReply, err := s.beginLogicalSwitch(ctx, item.Machine, item.ConversationID, logicalSwitchRequest{
		OperationID: item.OperationID, ExpectedEpoch: item.ExpectedEpoch, MachineID: item.Target.Machine,
		Runtime: item.Target.Runtime, Channel: item.Target.Channel, Launcher: item.Target.Launcher, Model: item.Target.Model, Effort: item.Target.Effort, PermissionMode: permission,
		AllowOfflineSource: machineFallback,
	})
	// The row can still be cached when the original launcher's live check finds its link down.
	// Keep this automatic return's durable operation and recheck its epoch and settings on the next pass.
	if automaticRestore && err != nil {
		linkErr := busError(err)
		if errors.Is(linkErr, apierr.ErrOffline) || errors.Is(linkErr, rpc.ErrClosed) {
			return false
		}
	}
	if conversationSwitchBusyError(err) {
		if item.FreshSegment {
			item.Outcome, item.Phase, item.Code, item.Reason = conversationSwitchRefused, "rejected", assistantwire.CodeConversationBusy, err.Error()
			return true
		}
		item.Outcome, item.Phase = conversationSwitchQueued, ""
		return false
	}
	if err != nil {
		item.Outcome, item.Phase, item.Reason = conversationSwitchRefused, "rejected", err.Error()
		return true
	}
	phase := "preparing"
	if m, ok := opReply.(map[string]any); ok {
		if p, _ := m["phase"].(string); p != "" {
			phase = p
		}
	}
	item.Outcome, item.Phase, item.Reason = conversationSwitchSwitching, phase, ""
	s.logicalChanged()
	s.historyWake()
	return true
}

// runConversationSwitchInPlace switches item without a new segment (classifySwitch: live or resume): its target goes
// on the conversation as its pick does, so the next turn runs on it in the same session and epoch, and the computer
// switches the running process or restarts it on the same session. No summary is made, so it is switched at once.
func (s *Service) runConversationSwitchInPlace(ctx context.Context, item *conversationSwitchItem, level proto.SwitchLevel) bool {
	_, err := s.pickModel(ctx, item.ConversationID, item.Machine, proto.ModelPick{
		Runtime: item.Target.Runtime, Channel: item.Target.Channel, Launcher: item.Target.Launcher,
		Model: item.Target.Model, Effort: item.Target.Effort,
	}, s.lang(ctx))
	if conversationSwitchBusyError(err) {
		item.Outcome, item.Phase = conversationSwitchQueued, ""
		return false
	}
	if err != nil {
		item.Outcome, item.Phase, item.Reason = conversationSwitchRefused, "rejected", err.Error()
		return true
	}
	item.Outcome, item.Phase, item.Reason, item.Level = conversationSwitchSwitched, "accepted", "", level
	s.logicalChanged()
	s.historyWake()
	return true
}

// epochAfter is the conversation's epoch once item switched: a handoff begins a new segment, a live switch or a
// resume keeps the one it ran on.
func (item conversationSwitchItem) epochAfter() int64 {
	if item.Level == switchLive || item.Level == switchResume {
		return item.ExpectedEpoch
	}
	return item.ExpectedEpoch + 1
}

func (s *Service) runConversationSwitchesLocked(ctx context.Context, state *conversationSwitchState) bool {
	if len(state.Batches) == 0 {
		return false
	}
	st, ok := s.store().(logicalSwitchStore)
	if !ok {
		return false
	}
	changed := false
	for bi := range state.Batches {
		batch := &state.Batches[bi]
		for ii := range batch.Items {
			if s.runConversationSwitchItem(ctx, st, state, batch, &batch.Items[ii]) {
				changed = true
			}
		}
	}
	now := time.Now()
	if s.limitFallbacksLocked(ctx, state, now) {
		changed = true
	}
	if s.machineFallbacksLocked(ctx, state, now) {
		changed = true
	}
	if s.autoFreshSegmentsLocked(state, now) {
		changed = true
	}
	return changed
}

func conversationSwitchReportNote(batchID string, preview, settled bool, items []conversationSwitchItem) string {
	if preview {
		return ""
	}
	if !settled {
		if batchID != "" {
			return fmt.Sprintf("Switch is still in progress (settled: false). Poll conversations_switch with batch_id %q until settled is true before confirming completion.", batchID)
		}
		return "Switch is still in progress (settled: false). Switching or queued items are not complete yet."
	}
	switched, refused := 0, 0
	for _, item := range items {
		switch item.Outcome {
		case conversationSwitchSwitched:
			switched++
		case conversationSwitchRefused:
			refused++
		}
	}
	switch {
	case refused > 0 && switched == 0:
		return "Switch settled with no conversations switched; check each item's reason."
	case refused > 0:
		return "Switch settled with partial results; check each item's outcome and reason."
	default:
		return "Switch settled; all items completed."
	}
}

func newConversationSwitchReport(batchID, restoreOf string, preview bool, items []conversationSwitchItem) conversationSwitchReport {
	out := make([]conversationSwitchItem, len(items))
	copy(out, items)
	if !preview {
		for i := range out {
			if out[i].Phase != "" {
				continue
			}
			switch out[i].Outcome {
			case conversationSwitchSwitched:
				out[i].Phase = "accepted"
			case conversationSwitchRefused:
				out[i].Phase = "rejected"
			}
		}
	}
	settled := conversationSwitchItemsSettled(out)
	return conversationSwitchReport{
		BatchID:   batchID,
		Preview:   preview,
		RestoreOf: restoreOf,
		Settled:   settled,
		Note:      conversationSwitchReportNote(batchID, preview, settled, out),
		Items:     out,
	}
}

func makeConversationSwitchReport(batch conversationSwitchBatch, preview bool) conversationSwitchReport {
	return newConversationSwitchReport(batch.ID, batch.RestoreOf, preview, batch.Items)
}

func conversationSwitchPreviewReport(items []conversationSwitchItem, restore string) conversationSwitchReport {
	return newConversationSwitchReport("", restore, true, items)
}

func (s *Service) previewConversationSwitches(ctx context.Context, a conversationsSwitchArgs, resolve conversationSwitchResolver) (conversationSwitchReport, error) {
	a.cancelUnfinished = true
	s.conversationSwitches.mu.Lock()
	defer s.conversationSwitches.mu.Unlock()
	state, _, err := s.loadConversationSwitches(ctx)
	if err != nil {
		return conversationSwitchReport{}, err
	}
	items, err := s.planConversationSwitches(ctx, state, a, resolve)
	if err != nil {
		return conversationSwitchReport{}, err
	}
	return conversationSwitchPreviewReport(items, a.RestoreBatchID), nil
}

func (s *Service) executeConversationSwitches(ctx context.Context, a conversationsSwitchArgs, space string, resolve conversationSwitchResolver, confirm conversationSwitchConfirm) (conversationSwitchReport, string, error) {
	a.cancelUnfinished = true
	var allowed map[string]bool
	if confirm != nil {
		s.conversationSwitches.mu.Lock()
		state, _, err := s.loadConversationSwitches(ctx)
		if err == nil {
			if s.runConversationSwitchesLocked(ctx, &state) {
				err = s.saveConversationSwitches(ctx, state)
			}
		}
		var items []conversationSwitchItem
		if err == nil {
			items, err = s.planConversationSwitches(ctx, state, a, resolve)
		}
		s.conversationSwitches.mu.Unlock()
		if err != nil {
			return conversationSwitchReport{}, "", err
		}
		if actionableConversationSwitchItems(items) == 0 {
			return newConversationSwitchReport("", a.RestoreBatchID, false, items), "", nil
		}
		ok, outcome, err := confirm(conversationSwitchSummary(items, a))
		if err != nil || !ok {
			if err == nil && outcome == "" {
				outcome = "declined"
			}
			return conversationSwitchReport{}, outcome, err
		}
		// allowed: what was confirmed for each actionable conversation, a cancel (true) or a switch (false).
		allowed = map[string]bool{}
		for _, item := range items {
			if item.Outcome != conversationSwitchRefused {
				allowed[item.Machine+"\x00"+item.ConversationID] = item.Cancel
			}
		}
	}

	s.conversationSwitches.mu.Lock()
	defer s.conversationSwitches.mu.Unlock()
	state, _, err := s.loadConversationSwitches(ctx)
	if err != nil {
		return conversationSwitchReport{}, "", err
	}
	if s.runConversationSwitchesLocked(ctx, &state) {
		if err := s.saveConversationSwitches(ctx, state); err != nil {
			return conversationSwitchReport{}, "", err
		}
	}
	items, err := s.planConversationSwitches(ctx, state, a, resolve)
	if err != nil {
		return conversationSwitchReport{}, "", err
	}
	if allowed != nil {
		for i := range items {
			if items[i].Outcome == conversationSwitchRefused {
				continue
			}
			cancel, ok := allowed[items[i].Machine+"\x00"+items[i].ConversationID]
			if !ok {
				items[i].Outcome, items[i].OperationID, items[i].Cancel = conversationSwitchRefused, "", false
				items[i].Reason = "the item became eligible while confirmation was open; preview and confirm it again"
			} else if cancel != items[i].Cancel {
				// A switch that activated (or settled) while confirmation was open is not cancelled, nor switched back unasked.
				items[i].Outcome, items[i].OperationID, items[i].Cancel = conversationSwitchRefused, "", false
				items[i].Reason = "the switch moved on while confirmation was open; preview and confirm it again"
			}
		}
	}
	if actionableConversationSwitchItems(items) == 0 {
		return newConversationSwitchReport("", a.RestoreBatchID, false, items), "", nil
	}
	batch := conversationSwitchBatch{ID: randomHex(16), Space: space, RestoreOf: a.RestoreBatchID, CreatedAt: time.Now().UTC(), Items: items}
	for i := range batch.Items {
		item := &batch.Items[i]
		switch {
		case item.Cancel:
			// A switch that has not activated is cancelled, not switched back. The item keeps the original operation's
			// ID, and the cancel runs only once this batch is saved (runConversationSwitchCancel).
			item.Outcome = conversationSwitchQueued
		case item.Outcome != conversationSwitchRefused:
			item.OperationID = randomHex(16)
			item.Outcome = conversationSwitchQueued
		}
	}
	state.Batches = append(state.Batches, batch)
	// The before-images and operation IDs are durable before the first node or
	// logical-segment mutation. This is the crash-recovery boundary.
	if err := s.saveConversationSwitches(ctx, state); err != nil {
		return conversationSwitchReport{}, "", err
	}
	s.conversationSwitches.idle = false
	if s.runConversationSwitchesLocked(ctx, &state) {
		if err := s.saveConversationSwitches(ctx, state); err != nil {
			return conversationSwitchReport{}, "", err
		}
	}
	s.conversationSwitches.settle(state)
	return makeConversationSwitchReport(state.Batches[len(state.Batches)-1], false), "", nil
}

func (s *Service) conversationSwitchStatus(ctx context.Context, id string, space *string) (conversationSwitchReport, error) {
	s.conversationSwitches.mu.Lock()
	defer s.conversationSwitches.mu.Unlock()
	state, found, err := s.loadConversationSwitches(ctx)
	if err != nil {
		return conversationSwitchReport{}, err
	}
	if s.runConversationSwitchesLocked(ctx, &state) {
		if err := s.saveConversationSwitches(ctx, state); err != nil {
			return conversationSwitchReport{}, err
		}
	}
	s.conversationSwitches.settle(state)
	if found {
		for _, batch := range state.Batches {
			if batch.ID == id && (space == nil || batch.Space == *space) {
				return makeConversationSwitchReport(batch, false), nil
			}
		}
	}
	return conversationSwitchReport{}, errConversationSwitchBatchNotFound
}

func (s *Service) wakeConversationSwitches() {
	book := &s.conversationSwitches
	book.mu.Lock()
	if book.scheduled || book.idle && (book.due.IsZero() || time.Now().Before(book.due)) {
		book.mu.Unlock()
		return
	}
	book.scheduled = true
	book.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		defer func() {
			book.mu.Lock()
			book.scheduled = false
			book.mu.Unlock()
		}()
		book.mu.Lock()
		defer book.mu.Unlock()
		state, _, err := s.loadConversationSwitches(ctx)
		if err != nil {
			s.logf("conversations_switch: load: %v", err)
			return
		}
		if s.runConversationSwitchesLocked(ctx, &state) {
			if err := s.saveConversationSwitches(ctx, state); err != nil {
				s.logf("conversations_switch: save: %v", err)
				return
			}
		}
		book.settle(state)
	}()
}

func writeConversationSwitchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errConversationSwitchBatchNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, errConversationSwitchInvalid):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Call(w, err)
	}
}

func (s *Service) conversationSwitchRoutes() {
	s.handle("POST /api/v1/assistant/conversation-switches", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var a conversationsSwitchArgs
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			apierr.Write(w, 400, errors.New("one JSON object is required"))
			return
		}
		if err := a.validate(false); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		explicitMachine := a.Machine
		defaultMachine := cmp.Or(explicitMachine, s.settings(r.Context()).MachineID)
		a.Machine = defaultMachine
		resolve := func(ctx context.Context, targetMachine, id string) (proto.Session, error) {
			machine := targetMachine
			if explicitMachine == "" && (machine == "" || machine == defaultMachine) {
				machine = cmp.Or(s.directionMachine(ctx, s.settings(ctx), id), defaultMachine)
			}
			machine = cmp.Or(machine, defaultMachine)
			row, ok := s.session(ctx, machine, id)
			if !ok {
				return proto.Session{}, fmt.Errorf("conversation not found")
			}
			row.MachineID = machine
			return row, nil
		}
		if a.Preview {
			report, err := s.previewConversationSwitches(r.Context(), a, resolve)
			if err != nil {
				writeConversationSwitchError(w, err)
				return
			}
			apierr.WriteJSON(w, report)
			return
		}
		report, _, err := s.executeConversationSwitches(r.Context(), a, "", resolve, nil)
		if err != nil {
			writeConversationSwitchError(w, err)
			return
		}
		apierr.WriteJSON(w, report)
	})
	s.handle("GET /api/v1/assistant/conversation-switches/{batch}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		report, err := s.conversationSwitchStatus(r.Context(), r.PathValue("batch"), nil)
		if err != nil {
			writeConversationSwitchError(w, err)
			return
		}
		apierr.WriteJSON(w, report)
	})
}

func (s *Service) toolConversationsSwitch(ctx context.Context, machine, self string, raw json.RawMessage) (string, error) {
	var a conversationsSwitchArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	status := a.BatchID != ""
	if err := a.validate(status); err != nil {
		return "", err
	}
	space, err := s.knownSpace(ctx, self)
	if err != nil {
		return "", err
	}
	a.space = &space
	if status {
		report, err := s.conversationSwitchStatus(ctx, a.BatchID, &space)
		if err != nil {
			return "", err
		}
		encoded, _ := json.MarshalIndent(report, "", "  ")
		return string(encoded), nil
	}
	explicitMachine := a.Machine
	defaultMachine := cmp.Or(explicitMachine, s.settings(ctx).MachineID)
	a.Machine = defaultMachine
	resolve := func(ctx context.Context, targetMachine, id string) (proto.Session, error) {
		if explicitMachine == "" && (targetMachine == "" || targetMachine == defaultMachine) {
			row, err := s.accessibleConversation(ctx, self, id)
			if err != nil {
				return proto.Session{}, err
			}
			row.MachineID = cmp.Or(row.MachineID, defaultMachine)
			return row, nil
		}
		target := cmp.Or(targetMachine, defaultMachine)
		row, err := s.accessibleConversationOnMachine(ctx, target, self, id)
		if err != nil {
			return proto.Session{}, err
		}
		row.MachineID = cmp.Or(row.MachineID, target)
		return row, nil
	}
	if a.Preview {
		report, err := s.previewConversationSwitches(ctx, a, resolve)
		if err != nil {
			return "", err
		}
		encoded, _ := json.MarshalIndent(report, "", "  ")
		return "Preview, nothing done yet\n" + string(encoded), nil
	}
	confirm := func(summary string) (bool, string, error) {
		return s.confirmOutbound(ctx, machine, self, "conversations_switch", "", summary, raw)
	}
	report, outcome, err := s.executeConversationSwitches(ctx, a, space, resolve, confirm)
	if err != nil {
		return "", err
	}
	if outcome != "" {
		return outboundNotDone(outcome, "The user declined on the phone: no conversation was switched and nothing was sent.", "no conversation was switched and nothing was sent"), nil
	}
	encoded, _ := json.MarshalIndent(report, "", "  ")
	return string(encoded), nil
}
