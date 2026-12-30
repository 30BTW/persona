package strength

import (
	"context"
	"strings"
	"time"
)

type exerciseMatch struct {
	ID         string     `json:"id"`
	ExerciseID ExerciseID `json:"exercise_id,omitempty"`
	CatalogKey CatalogKey `json:"catalog_key,omitempty"`
	Source     string     `json:"source"`
	Name       string     `json:"name"`
	Aliases    []string   `json:"aliases,omitempty"`
	Equipment  string     `json:"equipment"`
	Primary    []string   `json:"primary_muscles"`
	Secondary  []string   `json:"secondary_muscles"`
	Archived   bool       `json:"archived"`
}

func matchesMuscle(muscle string, groups ...[]string) bool {
	if muscle == "" {
		return true
	}
	for _, group := range groups {
		for _, label := range group {
			if strings.EqualFold(label, muscle) {
				return true
			}
		}
	}
	return false
}

func matchesExercise(ex Exercise, query string) bool {
	return toolMatch(ex.Name+" "+strings.Join(ex.Aliases, " ")+" "+ex.Equipment, query)
}

// Catalog keys identify templates. Only saved movements have an exercise_id.
func (s *Strength) SearchExercises(ctx context.Context, query, muscle string, includeArchived bool) (any, error) {
	exercises, err := s.Exercises(ctx, includeArchived)
	if err != nil {
		return nil, err
	}
	matches := []exerciseMatch{}
	for _, ex := range exercises {
		if ex.DeletedAt != nil || (!includeArchived && ex.ArchivedAt != nil) || !matchesExercise(ex, query) || !matchesMuscle(muscle, ex.PrimaryMuscles, ex.SecondaryMuscles) {
			continue
		}
		matches = append(matches, exerciseMatch{
			ID: string(ex.ID), ExerciseID: ex.ID, CatalogKey: ex.CatalogKey, Source: "user",
			Name: ex.Name, Aliases: ex.Aliases, Equipment: ex.Equipment,
			Primary: ex.PrimaryMuscles, Secondary: ex.SecondaryMuscles, Archived: ex.ArchivedAt != nil,
		})
	}
	if s.catalog != nil {
		entries, err := s.catalog.SearchCatalog(ctx, query, len(staticCatalogMovements))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if matchesMuscle(muscle, entry.Primary, entry.Secondary) {
				matches = append(matches, exerciseMatch{
					ID: string(entry.Key), CatalogKey: entry.Key, Source: "builtin",
					Name: entry.Name.For(s.locale), Equipment: entry.Equipment, Primary: entry.Primary, Secondary: entry.Secondary,
				})
			}
		}
	}
	return map[string]any{"exercises": matches}, nil
}

type planSummary struct {
	ID         PlanID    `json:"plan_id"`
	Day        string    `json:"day"`
	Revision   int64     `json:"revision"`
	UpdatedAt  time.Time `json:"updated_at"`
	EntryCount int       `json:"entry_count"`
}

type prescription struct {
	ExerciseID   ExerciseID `json:"exercise_id"`
	Name         string     `json:"name"`
	Sets         int        `json:"sets"`
	Reps         int        `json:"reps"`
	TargetWeight *float64   `json:"target_weight_kg"`
	LastWeight   *float64   `json:"last_working_weight_kg"`
}

// ReadPlans reports the saved revision. A previous working load is a hint
// for repeating the plan, never a prescribed load.
func (s *Strength) ReadPlans(ctx context.Context, id PlanID) (any, error) {
	plans, err := s.Plans(ctx)
	if err != nil {
		return nil, err
	}
	list := []planSummary{}
	for _, plan := range plans {
		day := plan.Day
		if day.IsZero() {
			day = plan.UpdatedAt
		}
		summary := planSummary{ID: plan.ID, Day: day.In(s.location).Format(time.DateOnly), Revision: plan.Revision,
			UpdatedAt: plan.UpdatedAt, EntryCount: len(plan.Entries)}
		if id == "" {
			list = append(list, summary)
			continue
		}
		if plan.ID != id {
			continue
		}
		entries := make([]prescription, 0, len(plan.Entries))
		now := s.clock.Now()
		for _, entry := range plan.Entries {
			ex, err := s.store.Exercise(ctx, entry.ExerciseID)
			if err != nil {
				return nil, err
			}
			row := prescription{ExerciseID: entry.ExerciseID, Sets: entry.Sets, Reps: entry.Reps}
			if ex != nil {
				row.Name = ex.Name
			}
			row.LastWeight, err = s.lastWorkingWeight(ctx, entry.ExerciseID, now)
			if err != nil {
				return nil, err
			}
			entries = append(entries, row)
		}
		return map[string]any{"found": true, "plan": summary, "entries": entries}, nil
	}
	if id != "" {
		return map[string]bool{"found": false}, nil
	}
	return map[string]any{"plans": list}, nil
}

func (s *Strength) lastWorkingWeight(ctx context.Context, id ExerciseID, now time.Time) (*float64, error) {
	last, err := s.store.ListSets(ctx, SetFilter{ExerciseID: id, ActiveOnly: true, WorkingOnly: true, Until: now.Add(time.Nanosecond), Limit: 1})
	if err != nil || len(last) == 0 {
		return nil, err
	}
	return &last[0].WeightKg, nil
}
