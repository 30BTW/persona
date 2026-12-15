package reworkescalation

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
)

// Deps are the root primitives the ladder cannot own: reading routing/catalog state and starting the continuation
// or owner decision through the Service. The root Service implements them with thin methods; all types stay scalar or
// come from already-guarded packages so this component declares no exported-field record.
type Deps interface {
	ReworkRouting(ctx context.Context, todoID string) (*db.ModelRoutingRow, error)
	ReworkProfile(ctx context.Context) (*models.ModelProfile, error)
	ReworkHandoff(ctx context.Context, todoID, machine, launcher, model, effort, tier, prompt, action string, nextIndex, round int) error
	ReworkEmit(ctx context.Context, detail map[string]any)
	ReworkOwner(ctx context.Context, todoID, reason string) error
}

// Bridge adapts Deps to the policy Host and runs one rework round. It holds no state.
type Bridge struct{ d Deps }

// NewBridge builds the adapter.
func NewBridge(d Deps) Bridge { return Bridge{d: d} }

func (b Bridge) levels(ctx context.Context, r *db.ModelRoutingRow) []string {
	p, err := b.d.ReworkProfile(ctx)
	if err != nil || p == nil {
		return nil
	}
	return EffortLevelsOf(TierList(p, r.Tier), r.Launcher, r.Model)
}

func (b Bridge) ReworkDispatch(ctx context.Context, id string) (string, string, string, string, int, int, []string, bool) {
	r, err := b.d.ReworkRouting(ctx, id)
	if err != nil || r == nil {
		return "", "", "", "", 0, 0, nil, false
	}
	return r.Tier, r.Launcher, r.Model, r.Effort, r.Candidate, r.Of, b.levels(ctx, r), true
}

func (b Bridge) ReworkContinuation(ctx context.Context, id, machine, launcher, model, effort, tier, prompt, action string, idx, round int) error {
	if idx >= 0 { // strict ordered position: never let the pace scorer pick another candidate
		if p, err := b.d.ReworkProfile(ctx); err == nil && p != nil {
			if l, m, e, ok := ResolveCandidate(p, tier, idx); ok {
				launcher, model, effort = l, m, e
			}
		}
	}
	return b.d.ReworkHandoff(ctx, id, machine, launcher, model, effort, tier, prompt, action, idx, round)
}

func (b Bridge) ReworkEmit(ctx context.Context, d map[string]any) { b.d.ReworkEmit(ctx, d) }
func (b Bridge) ReworkHandToOwner(ctx context.Context, id, reason string) error {
	return b.d.ReworkOwner(ctx, id, reason)
}

// Run applies cfg to one rework round whose ledger history is given as parallel verdict/kind slices. It returns
// whether the ladder executed a continuation/owner hand-off (the caller then skips the ordinary send).
func (b Bridge) Run(ctx context.Context, cfg Config, todoID, machine, kind, text string, verdicts, kinds []string) (string, bool, error) {
	if !cfg.Enabled() {
		return ActionStay, false, nil
	}
	r, err := b.d.ReworkRouting(ctx, todoID)
	if err != nil || r == nil {
		return ActionStay, false, err
	}
	in := PlanInput(r.Tier, kind, false, verdicts, kinds, r.Effort, b.levels(ctx, r), r.Candidate, r.Of)
	return Execute(ctx, b, cfg, in, todoID, machine, text)
}
