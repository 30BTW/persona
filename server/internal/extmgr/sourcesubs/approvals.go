package sourcesubs

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

type extSubscriptionExpected struct {
	Label           string               `json:"label"`
	SourceName      string               `json:"source_name,omitempty"`
	IntervalSeconds int                  `json:"interval_seconds,omitempty"`
	DailyAt         string               `json:"daily_at,omitempty"`
	ToInbox         bool                 `json:"to_inbox,omitempty"`
	ToKB            bool                 `json:"to_kb,omitempty"`
	TriageRules     string               `json:"triage_rules,omitempty"`
	FallbackTier    string               `json:"fallback_tier,omitempty"`
	Recipe          subscriptions.Recipe `json:"recipe"`
}

type extSubscriptionDurableMeta struct {
	TargetID         string                  `json:"target_id,omitempty"`
	ExpectedRevision int64                   `json:"expected_revision,omitempty"`
	BeforeIDs        []string                `json:"before_ids,omitempty"`
	ResolvedRecipe   *subscriptions.Recipe   `json:"resolved_recipe,omitempty"`
	PatchRecipe      *subscriptions.Recipe   `json:"patch_recipe,omitempty"`
	ExpectedAfter    extSubscriptionExpected `json:"expected_after"`
	HasDryRun        bool                    `json:"has_dry_run,omitempty"`
	Warnings         json.RawMessage         `json:"warnings,omitempty"`
	DeleteData       bool                    `json:"delete_data,omitempty"`
}

func buildSubscriptionDurable(
	by asker,
	a saveArgs,
	meta extSubscriptionDurableMeta,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approval.Durable {
	sort.Strings(meta.BeforeIDs)
	rawArgs, err := json.Marshal(a)
	if err != nil {
		return nil
	}
	d, err := approval.NewDurable(approval.FamilyExtSubscription, "subscription_save", rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(meta)
	if err != nil {
		return nil
	}
	d = d.WithOrigin(by.machine, by.session).
		WithPolicy(ix.DecisionClass, ix.Private, false).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

// ExecuteApproval applies a stored approval of a change after a restart, when what the card said still holds.
func (h Sources) ExecuteApproval(ctx context.Context, d approval.Durable, r proto.Resolution) (string, error) {
	ix := proto.Interaction{
		ID:            d.InteractionID(),
		MachineID:     d.MachineID(),
		SessionID:     d.SessionID(),
		Kind:          proto.IxPermission,
		ToolName:      d.ToolName(),
		ToolInput:     d.CanonicalArgs(),
		DecisionClass: d.DecisionClass(),
		Private:       d.Private(),
	}
	if (!r.UserAllowed() && !(!d.Private() && proto.AutonomousAllowed(ix, r, time.Now()))) || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	if !h.subs.Running() {
		return "", fmt.Errorf("%w: subscriptions are not running", approval.ErrNotApplied)
	}
	var a saveArgs
	if err := json.Unmarshal(d.CanonicalArgs(), &a); err != nil {
		return "", fmt.Errorf("%w: invalid subscription arguments: %v", approval.ErrNotApplied, err)
	}
	var meta extSubscriptionDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil {
		return "", fmt.Errorf("%w: invalid subscription metadata: %v", approval.ErrNotApplied, err)
	}
	switch a.Action {
	case "create":
		if meta.ResolvedRecipe == nil {
			return "", fmt.Errorf("%w: missing subscription recipe", approval.ErrNotApplied)
		}
		p, err := a.patch(1, nil)
		if err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		currentSource := h.cachedSource(ctx, a.Connector, a.Source)
		if currentSource == nil {
			return "", approval.ErrStale
		}
		currentMin := 0
		if currentSource.MinIntervalSeconds != nil {
			currentMin = *currentSource.MinIntervalSeconds
		}
		currentBase := subscriptions.Subscription{
			Connector: a.Connector, Source: a.Source, SourceName: currentSource.Name,
			Label: currentSource.Name, Recipe: *meta.ResolvedRecipe,
			IntervalSeconds: subscriptions.DefaultInterval(meta.ResolvedRecipe.Mode, currentMin), SourceMin: currentMin,
		}
		if meta.ResolvedRecipe.Mode == wire.ConnectorSubscriptionModeSnapshot {
			currentBase.DailyAt = "08:00"
		}
		currentAfter := subscriptions.Patched(currentBase, p)
		if currentAfter.Label != meta.ExpectedAfter.Label || currentAfter.SourceName != meta.ExpectedAfter.SourceName ||
			currentAfter.IntervalSeconds != meta.ExpectedAfter.IntervalSeconds || currentAfter.DailyAt != meta.ExpectedAfter.DailyAt ||
			!subscriptions.SameRecipe(currentAfter.Recipe, meta.ExpectedAfter.Recipe) {
			return "", approval.ErrStale
		}
		beforeSet := make(map[string]bool, len(meta.BeforeIDs))
		for _, id := range meta.BeforeIDs {
			beforeSet[id] = true
		}
		existing, _, err := h.subs.Service().List(ctx, subscriptions.Filter{Connector: a.Connector})
		if err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		for _, candidate := range existing {
			if candidate.Source == a.Source && candidate.Label == meta.ExpectedAfter.Label && !beforeSet[candidate.ID] {
				return "", approval.ErrStale
			}
		}
		created, err := h.subs.Service().Create(ctx, subscriptions.CreateRequest{
			Connector: a.Connector, Source: a.Source, Recipe: meta.PatchRecipe, Label: deref(a.Label),
		}, subscriptionActor)
		if err != nil {
			return "", err
		}
		p.Label = nil
		if !emptyPatch(created, p) {
			p.Revision = created.Revision
			if created, err = h.subs.Service().Update(ctx, created.ID, p, subscriptionActor); err != nil {
				return subscriptionApplyJSON(map[string]any{"saved": true, "subscription": nil,
					"warning": "made with both destinations off; its other settings failed: " + err.Error()})
			}
		}
		out := map[string]any{"saved": true, "subscription": subscriptionLine(created),
			"undo": "subscription_save with action delete (the user confirms again)"}
		if len(meta.Warnings) > 0 {
			out["warnings"] = meta.Warnings
		}
		return subscriptionApplyJSON(out)

	case "update":
		p, err := a.patch(meta.ExpectedRevision, meta.PatchRecipe)
		if err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		current, _, err := h.subs.Service().Get(ctx, meta.TargetID)
		if err != nil {
			if subscriptionConflict(err) {
				return "", approval.ErrStale
			}
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		if current.Revision != meta.ExpectedRevision {
			return "", approval.ErrStale
		}
		currentAfter := subscriptions.Patched(current, p)
		if currentAfter.Label != meta.ExpectedAfter.Label || currentAfter.IntervalSeconds != meta.ExpectedAfter.IntervalSeconds ||
			currentAfter.DailyAt != meta.ExpectedAfter.DailyAt || currentAfter.ToInbox != meta.ExpectedAfter.ToInbox ||
			currentAfter.ToKB != meta.ExpectedAfter.ToKB || currentAfter.TriageRules != meta.ExpectedAfter.TriageRules ||
			currentAfter.FallbackTier != meta.ExpectedAfter.FallbackTier || !subscriptions.SameRecipe(currentAfter.Recipe, meta.ExpectedAfter.Recipe) {
			return "", approval.ErrStale
		}
		p.Revision = current.Revision
		saved, err := h.subs.Service().Update(ctx, current.ID, p, subscriptionActor)
		if subscriptionConflict(err) {
			return "", approval.ErrStale
		}
		if err != nil {
			return "", err
		}
		out := map[string]any{"saved": true, "subscription": subscriptionLine(saved), "previous": previousOf(current, p),
			"undo": "subscription_save update with previous and the new revision puts it back (the user confirms again)"}
		if meta.HasDryRun {
			if len(meta.Warnings) > 0 {
				out["warnings"] = meta.Warnings
			}
			out["existing"] = cmpOr(p.Existing, subscriptions.ExistingDigest)
		}
		return subscriptionApplyJSON(out)

	case "delete":
		current, _, err := h.subs.Service().Get(ctx, meta.TargetID)
		if err != nil {
			if subscriptionConflict(err) {
				return "", approval.ErrStale
			}
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
		if current.Revision != meta.ExpectedRevision {
			return "", approval.ErrStale
		}
		if err := h.subs.Service().DeleteAt(ctx, current.ID, current.Revision, meta.DeleteData, subscriptionActor); err != nil {
			if subscriptionConflict(err) {
				return "", approval.ErrStale
			}
			return "", err
		}
		return subscriptionApplyJSON(map[string]any{"saved": true, "deleted": current.ID, "deleted_data": meta.DeleteData})

	default:
		return "", fmt.Errorf("%w: unsupported subscription action %q", approval.ErrNotApplied, a.Action)
	}
}
