package strength

import (
	"context"
	"time"
)

// Only the source ID crosses the page boundary. Re-read and validate the
// whole prescription before creating a single, unlinked, open workout draft.
func (s *Strength) repeatDraft(ctx context.Context, state pageState, planID string) (Draft, error) {
	exercises, err := s.exerciseMap(ctx)
	if err != nil {
		return Draft{}, err
	}
	now := s.clock.Now()
	var body DraftBody
	switch state.Page {
	case "strength.workout":
		workout, sets, err := s.Workout(ctx, WorkoutID(state.Workout))
		if err != nil {
			return Draft{}, err
		}
		if workout == nil {
			return Draft{}, ErrNotFound
		}
		for _, set := range sets {
			if set.DeletedAt == nil {
				body.Sets = append(body.Sets, DraftSet{ExerciseID: set.ExerciseID, WeightKg: set.WeightKg, Reps: set.Reps, Warmup: set.Warmup})
			}
		}
	case "strength.plans":
		if !validRecordID(planID, 128) {
			return Draft{}, ErrInvalidPlan
		}
		plans, err := s.Plans(ctx)
		if err != nil {
			return Draft{}, err
		}
		for _, plan := range plans {
			if plan.ID == PlanID(planID) {
				body.Sets, err = s.planSets(ctx, plan, exercises, now)
				if err != nil {
					return Draft{}, err
				}
				break
			}
		}
	default:
		return Draft{}, ErrInvalidDraft
	}
	if err := validateSettlementBody(DraftWorkout, body, exercises, now); err != nil {
		return Draft{}, err
	}
	return s.store.CreateDraft(ctx, Draft{ID: DraftID(newOpaqueID("draft")), Kind: DraftWorkout,
		Status: DraftOpen, Revision: 1, Body: body, CreatedAt: now, UpdatedAt: now})
}

// A plan prescribes reps, not load. Use the latest working weight once per
// movement, including a real zero for a bodyweight set.
func (s *Strength) planSets(ctx context.Context, plan Plan, exercises map[ExerciseID]Exercise, now time.Time) ([]DraftSet, error) {
	var rows []DraftSet
	weights := map[ExerciseID]float64{}
	for _, entry := range plan.Entries {
		if validatePlanEntry(entry, exercises) != nil || entry.Sets > maxDraftSets-len(rows) {
			return nil, ErrInvalidPlan
		}
		id := entry.ExerciseID
		if _, ok := weights[id]; !ok {
			last, err := s.store.ListSets(ctx, SetFilter{ExerciseID: id, ActiveOnly: true, WorkingOnly: true, Until: now.Add(time.Nanosecond), Limit: 1})
			if err != nil {
				return nil, err
			}
			weights[id] = 0
			if len(last) > 0 {
				weights[id] = last[0].WeightKg
			}
		}
		for range entry.Sets {
			rows = append(rows, DraftSet{ExerciseID: id, WeightKg: weights[id], Reps: entry.Reps})
		}
	}
	return rows, nil
}
