package project

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const MaxChoices = 12

var (
	ErrStale     = errors.New("The project or calendar changed. Ask for a new plan before saving dates.")
	ErrSelection = errors.New("Choose up to twelve distinct open tasks with blank due dates and the exact proposed finish dates.")
)

type Choice struct {
	TaskID string `json:"task_id"`
	Due    string `json:"due"`
}

type Receipt struct {
	GoalID string   `json:"goal_id"`
	Saved  []Choice `json:"saved"`
}

func revision(schedule Schedule) (string, error) {
	h := sha256.New()
	h.Write([]byte("project-schedule-v1\n"))
	if err := json.NewEncoder(h).Encode(schedule); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Apply is called inside a single Storage.Update. Recompute the estimate,
// validate every choice and publish a checked copy only after all edits
// succeed. A revision identifies a preview and never grants permission.
func Apply(b *kernel.Base, goalID string, now time.Time, o Options, token string, choices []Choice) (Receipt, error) {
	if len(choices) == 0 || len(choices) > MaxChoices {
		return Receipt{}, ErrSelection
	}
	current, err := Plan(b, goalID, now, o)
	if err != nil {
		return Receipt{}, err
	}
	if token == "" || current.Revision != token {
		return Receipt{}, ErrStale
	}
	allowed := map[string]string{}
	for _, row := range current.Tasks {
		if row.CanFill {
			allowed[row.ID] = row.Finish
		}
	}
	for _, choice := range choices {
		if choice.Due == "" || allowed[choice.TaskID] != choice.Due {
			return Receipt{}, ErrSelection
		}
		delete(allowed, choice.TaskID)
	}
	original, _, err := b.Find(goalID)
	if err != nil {
		return Receipt{}, ErrGoal
	}
	next := *original
	next.Entities = make([]*kernel.Entity, len(original.Entities))
	for i, e := range original.Entities {
		copy := *e
		copy.Values = maps.Clone(e.Values)
		next.Entities[i] = &copy
	}
	for _, choice := range choices {
		_, err := next.PutEntity(b, kernel.EntityInput{ID: choice.TaskID, Values: map[string]any{"due": choice.Due}}, now.UTC())
		if err != nil {
			return Receipt{}, err
		}
	}
	*original = next
	return Receipt{GoalID: goalID, Saved: slices.Clone(choices)}, nil
}
