package strength

import (
	"context"
	"math"
	"slices"
	"time"
)

// PlanUpdate replaces the entries of one revision. A zero Day retains the
// saved date. A supplied Day uses the owner's time zone.
type PlanUpdate struct {
	ID               PlanID
	ExpectedRevision int64
	Day              time.Time
	Entries          []PlanEntry
}

type PlanChange struct {
	Before Plan
	After  Plan
}

func (c PlanChange) Changed() bool { return c.Before.Revision != c.After.Revision }

// LocalDay uses the same date for reads and approval previews, including plans
// imported without a Day.
func (p Plan) LocalDay(loc *time.Location) string {
	day := p.Day
	if day.IsZero() {
		day = p.UpdatedAt
	}
	return day.In(loc).Format(time.DateOnly)
}

func (s *Strength) PreviewPlanUpdate(ctx context.Context, update PlanUpdate) (PlanChange, error) {
	return s.revisePlan(ctx, update, false)
}

func (s *Strength) UpdatePlan(ctx context.Context, update PlanUpdate) (PlanChange, error) {
	return s.revisePlan(ctx, update, true)
}

func (s *Strength) revisePlan(ctx context.Context, update PlanUpdate, save bool) (PlanChange, error) {
	if s.store == nil {
		return PlanChange{}, ErrUnavailable
	}
	if !validRecordID(string(update.ID), 128) || update.ExpectedRevision < 1 || len(update.Entries) == 0 || len(update.Entries) > maxDraftSets {
		return PlanChange{}, ErrInvalidPlan
	}
	return s.store.revisePlan(ctx, update, s.clock.Now(), save)
}

func checkPlanRevision(current Plan, found bool, expected int64) error {
	if !found {
		return ErrNotFound
	}
	if current.Revision != expected {
		return ErrPlanRevision
	}
	return nil
}

func preparePlanChange(current Plan, update PlanUpdate, exercises map[ExerciseID]Exercise, at time.Time) (PlanChange, error) {
	for _, entry := range update.Entries {
		if err := validatePlanEntry(entry, exercises); err != nil {
			return PlanChange{}, err
		}
	}
	change := PlanChange{Before: current, After: current}
	newDay := !update.Day.IsZero() && update.Day.Format(time.DateOnly) != current.LocalDay(update.Day.Location())
	if !newDay && slices.Equal(current.Entries, update.Entries) {
		return change, nil
	}
	if current.Revision == math.MaxInt64 {
		return PlanChange{}, ErrInvalidPlan
	}
	if newDay {
		change.After.Day = update.Day
	} else if current.Day.IsZero() {
		// Preserve the date shown by health_plans before changing UpdatedAt.
		change.After.Day = current.UpdatedAt
	}
	change.After.Entries = slices.Clone(update.Entries)
	change.After.Revision++
	change.After.UpdatedAt = at
	return change, nil
}
