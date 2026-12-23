package ownercard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	TaskUpdateTool       = "task_update"
	LegacyTodoUpdateTool = "todo_update"
)

func IsTodoUpdateTool(tool string) bool {
	return tool == TaskUpdateTool || tool == LegacyTodoUpdateTool
}

// ValidateTaskEditPlan uses the advertised tool's input fields and returns its task ID.
func ValidateTaskEditPlan(tool string, args json.RawMessage) (string, error) {
	switch tool {
	case TaskUpdateTool:
		id, _, err := tododir.DecodeTaskUpdate(args)
		if err != nil {
			return "", err
		}
		if target := strings.TrimSpace(id.String()); target != "" {
			return target, nil
		}
		return "", errors.New("a planned task edit requires an ID")
	case LegacyTodoUpdateTool:
		return validateLegacyTodoPlan(args)
	default:
		return "", errors.New("unsupported tool for a planned task edit")
	}
}

func validateLegacyTodoPlan(args json.RawMessage) (string, error) {
	var in struct {
		ID       string  `json:"id"`
		Title    *string `json:"title"`
		Notes    *string `json:"notes"`
		Priority *string `json:"priority"`
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return "", err
	}
	id := strings.TrimSpace(in.ID)
	if id == "" || in.Title == nil && in.Notes == nil && in.Priority == nil || in.Title != nil && strings.TrimSpace(*in.Title) == "" {
		return "", errors.New("a planned to-do edit requires an ID and a valid title, notes or priority")
	}
	if in.Priority != nil {
		if _, err := tododir.Priority(*in.Priority); err != nil {
			return "", err
		}
	}
	return id, nil
}

type planClaimKey struct{}

type planClaim struct {
	machine, session string
	execution        ActionExecution
	used             atomic.Bool
}

func planClaimFrom(ctx context.Context) (*planClaim, bool) {
	claim, ok := ctx.Value(planClaimKey{}).(*planClaim)
	return claim, ok
}

func (c *planClaim) consume(machine, session, tool string, canonical json.RawMessage) (*ActionExecution, error) {
	item := c.execution.Item
	if machine != c.machine || session != c.session || tool != item.Tool || string(canonical) != item.Canonical || !c.used.CompareAndSwap(false, true) {
		return nil, ErrOwnerActionProof
	}
	return &c.execution, nil
}

func IsPlanItem(ctx context.Context, execution ActionExecution) bool {
	claim, ok := planClaimFrom(ctx)
	return ok && execution.BatchID == claim.execution.BatchID && execution.Item.ID == claim.execution.Item.ID
}

// PlanCardAnswer spends only the bound grant, after the original tool has
// prepared its live card. Extra privacy, form or risk requirements stop the
// plan before Apply. Connector input is compared after its usual preparation.
func PlanCardAnswer(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	claim, ok := planClaimFrom(ctx)
	if !ok {
		return proto.Resolution{}, false, nil
	}
	class := claim.execution.Item.DecisionClass
	if ctx.Err() != nil || ix.Private || ix.Secret || ix.OwnerProposal || ix.Kind != proto.IxPermission ||
		len(ix.Fields) > 0 || len(ix.Questions) > 0 || len(ix.SenderOptions) > 0 || ix.Elicitation != nil ||
		!class.Valid() || proto.HigherDecisionClass(class, ix.DecisionClass) != class || ix.OutwardWrite && class != proto.DecisionOutward ||
		!ix.ExpiresAt.IsZero() && !time.Now().Before(ix.ExpiresAt) {
		return proto.Resolution{}, true, ErrOwnerActionProof
	}
	canonical, err := CanonicalAction(ix.ToolInput)
	if err == nil {
		_, err = claim.consume(ix.MachineID, ix.SessionID, ix.ToolName, canonical)
	}
	if err != nil {
		return proto.Resolution{}, true, err
	}
	yes := true
	return proto.Resolution{Allow: &yes, Reason: "exact owner-action decision " + claim.execution.BatchID}, true, nil
}

func ApplyPlanCard(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, bool, error) {
	answer, planned, err := PlanCardAnswer(ctx, ix)
	if !planned || err != nil {
		return approval.Outcome{}, planned, err
	}
	text, err := op.Apply(ctx, answer)
	return approval.Outcome{Text: text}, true, err
}

// ClaimTaskEdit spends the exact plan grant and returns the version bound to it.
// Direct tool calls have no plan grant or expected version.
func ClaimTaskEdit(ctx context.Context, machine, session, tool string, args json.RawMessage) (*time.Time, error) {
	claim, ok := planClaimFrom(ctx)
	if !ok {
		return nil, nil
	}
	canonical, err := CanonicalAction(args)
	if err != nil {
		return nil, err
	}
	execution, err := claim.consume(machine, session, tool, canonical)
	if err != nil || execution.Item.Revision == nil {
		return nil, ErrOwnerActionProof
	}
	expected := time.Unix(0, *execution.Item.Revision)
	return &expected, nil
}

func (book *ActionBook) claimPlanItem(ctx context.Context, plan ActionBatch, index int) (ActionExecution, error) {
	for attempt := 0; attempt < ownerActionCASRetries; attempt++ {
		doc, err := book.Read(ctx)
		if err != nil {
			return ActionExecution{}, err
		}
		for bi := range doc.Batches {
			batch := &doc.Batches[bi]
			if batch.ID != plan.ID {
				continue
			}
			if batch.CodeScriptHash == "" || batch.CodeScriptHash != plan.CodeScriptHash || batch.MachineID != plan.MachineID ||
				batch.SessionID != plan.SessionID || batch.FailedItem != "" || index >= len(batch.Items) {
				return ActionExecution{}, ErrOwnerActionProof
			}
			for _, prior := range batch.Items[:index] {
				if prior.State != ActionConsumed || prior.Outcome != "done" {
					return ActionExecution{}, ErrOwnerActionProof
				}
			}
			item := &batch.Items[index]
			if item.State != ActionGranted {
				return ActionExecution{}, ErrOwnerActionProof
			}
			now := time.Now().UTC()
			item.State, item.Outcome, item.ConsumedAt = ActionConsumed, "running", &now
			doc.Revision++
			saved, err := book.store.CompareSetting(ctx, ActionBookKey, doc.Revision-1, doc)
			if err != nil {
				return ActionExecution{}, err
			}
			if saved {
				return ActionExecution{BatchID: batch.ID, Item: *item, Position: index + 1, Total: len(batch.Items)}, nil
			}
			break
		}
	}
	return ActionExecution{}, ErrOwnerActionConflict
}

// RunPlan spends each grant before starting its tool and persists the stopping
// point even if the tool's context has ended. A running or failed grant can
// never be claimed again.
func (book *ActionBook) RunPlan(ctx context.Context, batch ActionBatch, call func(context.Context, ActionItem) (proto.ToolResult, error)) error {
	for i := range batch.Items {
		execution, err := book.claimPlanItem(ctx, batch, i)
		if err != nil {
			return err
		}
		claim := &planClaim{machine: batch.MachineID, session: batch.SessionID, execution: execution}
		result, runErr := call(context.WithValue(ctx, planClaimKey{}, claim), execution.Item)
		if runErr == nil && result.IsError {
			runErr = errors.New("the planned tool reported a failure; check the result before attempting another write")
		}
		if runErr == nil && (!claim.used.Load() || result.PendingApproval != nil) {
			runErr = errors.New("the planned write did not return a confirmed result for its grant")
		}
		persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, err = book.FinishBuiltin(persist, execution, runErr, false)
		cancel()
		if err != nil || runErr != nil {
			return errors.Join(runErr, err)
		}
	}
	return nil
}

func (book *ActionBook) PlanStatus(ctx context.Context, machine, session, id string) (string, error) {
	batch, found, err := book.Batch(ctx, id)
	if err != nil {
		return "", err
	}
	if !found || batch.MachineID != machine || batch.SessionID != session || batch.CodeScriptHash == "" {
		return "", ErrOwnerActionProof
	}
	type itemStatus struct {
		ID      string `json:"item_id"`
		Tool    string `json:"tool"`
		State   string `json:"state"`
		Outcome string `json:"outcome,omitempty"`
	}
	items := make([]itemStatus, 0, len(batch.Items))
	for _, item := range batch.Items {
		items = append(items, itemStatus{item.ID, item.Tool, item.State, item.Outcome})
	}
	raw, err := json.Marshal(struct {
		PlanID     string       `json:"plan_id"`
		ApprovalID string       `json:"approval_id"`
		Items      []itemStatus `json:"items"`
		FailedItem string       `json:"failed_item,omitempty"`
	}{batch.ID, ActionInteractionID(batch.ID, ""), items, batch.FailedItem})
	return string(raw), err
}
