package schedule

import (
	"context"

	"github.com/nwverse/persona/server/internal/modapi"
)

// MergeProofStore is the manager repository's post-commit delivery-fact surface.
type MergeProofStore interface {
	SaveWorkspaceDeliveryMerge(ctx context.Context, manager, todo string, proof modapi.WorkspaceMergeProof) (changed bool, err error)
	ConfirmedWorkspaceDeliveryMerge(ctx context.Context, manager, todo string, proof modapi.WorkspaceMergeProof) (confirmed bool, err error)
}

// MergeDirectionResolver returns the unique current direction above a to-do
// from authoritative supervisor/leader lineage; false means missing or
// ambiguous lineage and the caller stays silent.
type MergeDirectionResolver func(ctx context.Context, todoID string) (directionID string, found bool)

// MergeConfig wraps the existing workspace configuration port with the
// manager-scoped delivery confirmation. The frozen modapi.WorkspaceConfigPort
// contract does not grow; the module consumes this method through its own
// narrow interface assertion. The embedded field is unexported, so the type
// declares no exported record shape.
type MergeConfig struct {
	workspaceConfigPort
	lead    modapi.WorkspaceLeadAuthority
	store   MergeProofStore
	resolve MergeDirectionResolver
}

type workspaceConfigPort interface {
	modapi.WorkspaceConfigPort
}

// NewMergeConfig builds the delivery-aware config port, preserving the lead
// authority wrapper when the port carries one.
func NewMergeConfig(port modapi.WorkspaceConfigPort, store MergeProofStore, resolve MergeDirectionResolver) MergeConfig {
	cfg := MergeConfig{workspaceConfigPort: port, store: store, resolve: resolve}
	if lead, ok := port.(modapi.WorkspaceLeadAuthority); ok {
		cfg.lead = lead
	}
	return cfg
}

// AuthorizeDirectionLead forwards to the live lead authority wrapper so the
// decorator preserves every separate port interface the module asserts.
func (c MergeConfig) AuthorizeDirectionLead(ctx context.Context, call modapi.ToolCall, id modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error) {
	if c.lead == nil {
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	return c.lead.AuthorizeDirectionLead(ctx, call, id)
}

// ConfirmWorkspaceMerge re-reads the persisted fact and resolves the unique
// direction/tenure. It is the module-local delivery port method.
func (c MergeConfig) ConfirmWorkspaceMerge(ctx context.Context, todoID modapi.WorkspaceTaskID, proof modapi.WorkspaceMergeProof) (modapi.WorkspaceMergeDelivery, bool, error) {
	return confirmMerge(ctx, string(c.Manager()), c.store, c.resolve, c.workspaceConfigPort, string(todoID), proof)
}

// MergeManager persists the terminal merge proof and wakes workspace reclaim when it changes. The confirmed
// delivery fact is served to modules through MergeConfig.ConfirmWorkspaceMerge; the core no longer dispatches an
// internal merge event, because no core consumer remains (the generic module event contract stays in modapi).
type MergeManager struct {
	managerID func() string
	store     MergeProofStore
	wake      func()
	logf      func(format string, args ...any)
}

// NewMergeManager wires the merge observation collaborators.
func NewMergeManager(
	managerID func() string,
	store MergeProofStore,
	wake func(),
	logf func(format string, args ...any),
) MergeManager {
	return MergeManager{
		managerID: managerID,
		store:     store,
		wake:      wake,
		logf:      logf,
	}
}

// Observe persists the observation and wakes reclaim on a changed proof.
func (m MergeManager) Observe(ctx context.Context, todoID string, proof modapi.WorkspaceMergeProof) {
	if m.store == nil {
		return
	}
	changed, err := m.store.SaveWorkspaceDeliveryMerge(ctx, m.managerID(), todoID, proof)
	if err != nil {
		m.logf("task %s: save workspace merge evidence: %v", todoID, err)
	} else if changed && m.wake != nil {
		m.wake()
	}
}

// confirmMerge is the shared post-commit proof read and unique lineage
// resolution. Missing proof, conflict, absent or ambiguous lineage yields
// found=false without an error so every silent branch is indistinguishable to
// callers and creates no trigger, reminder or schedule.
func confirmMerge(
	ctx context.Context,
	managerID string,
	store MergeProofStore,
	resolve MergeDirectionResolver,
	directions modapi.WorkspaceConfigPort,
	todoID string,
	proof modapi.WorkspaceMergeProof,
) (modapi.WorkspaceMergeDelivery, bool, error) {
	var none modapi.WorkspaceMergeDelivery
	if todoID == "" || store == nil || !proof.CanonicalDelivery() {
		return none, false, nil
	}
	confirmed, err := store.ConfirmedWorkspaceDeliveryMerge(ctx, managerID, todoID, proof)
	if err != nil {
		return none, false, err
	}
	if !confirmed || resolve == nil || directions == nil {
		return none, false, nil
	}
	directionID, found := resolve(ctx, todoID)
	if !found || directionID == "" {
		return none, false, nil
	}
	view, err := directions.Direction(ctx, modapi.WorkspaceDirectionID(directionID))
	if err != nil || view.TenureID == "" {
		return none, false, nil
	}
	return modapi.WorkspaceMergeDelivery{
		TodoID: modapi.WorkspaceTaskID(todoID),
		Proof:  proof,
		Lineage: []modapi.WorkspaceMergeLineage{{
			Direction: modapi.WorkspaceDirectionID(directionID),
			Tenure:    view.TenureID,
		}},
	}, true, nil
}
