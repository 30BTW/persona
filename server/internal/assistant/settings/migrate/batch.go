package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const conversationBatchSize = 50

// planSnapshots are the exact versions read while constructing the confirmed plan. They are hashed into the plan
// digest and reused by newBatch; execution never refreshes them after digest validation.
type planSnapshots struct {
	Version    int                        `json:"version"`
	DefaultRaw string                     `json:"default_raw"`
	Tasks      map[string]json.RawMessage `json:"tasks"`
	Twin       json.RawMessage            `json:"twin,omitempty"`
	Launcher   string                     `json:"launcher"`
}

func newPlanSnapshots() *planSnapshots {
	return &planSnapshots{Version: 1, Tasks: map[string]json.RawMessage{}}
}

func (s *Service) newBatch(req assistantwire.AssistantMigrationCreateRequest,
	plan assistantwire.AssistantMigrationPlan, snapshots *planSnapshots, now time.Time) (*batch, error) {
	b := &batch{
		ID: s.newID(), RequestID: string(req.RequestID), PlanDigest: plan.PlanDigest,
		SourceMachineID: string(plan.SourceMachineID), TargetMachineID: string(req.TargetMachineID),
		State: assistantwire.AssistantMigrationBatchExecuting, Plan: plan,
		Steps: []*step{}, CreatedAt: now, UpdatedAt: now,
	}
	for _, item := range plan.Files {
		if !item.Selected || item.Status != assistantwire.AssistantMigrationReady {
			continue
		}
		b.Steps = append(b.Steps, &step{
			ID: string(item.ID), Kind: assistantwire.AssistantMigrationFile, Resource: item.Path, Path: item.Path,
			Selected: true, Status: assistantwire.AssistantMigrationPending,
		})
	}
	for _, item := range plan.Tasks {
		if !item.Selected || item.Status != assistantwire.AssistantMigrationReady {
			continue
		}
		before, ok := snapshots.Tasks[string(item.ID)]
		if !ok || len(before) == 0 {
			return nil, fmt.Errorf("confirmed snapshot for scheduled task %s is missing", item.ID)
		}
		b.Steps = append(b.Steps, &step{
			ID: string(item.ID), Kind: assistantwire.AssistantMigrationTask, Resource: string(item.ID), Title: item.Title,
			Selected: true, Status: assistantwire.AssistantMigrationPending, Before: before,
		})
	}
	if plan.InboxTwin.Selected && plan.InboxTwin.Status == assistantwire.AssistantMigrationReady {
		before := snapshots.Twin
		if len(before) == 0 {
			return nil, errors.New("confirmed Inbox AI twin snapshot is missing")
		}
		b.Steps = append(b.Steps, &step{
			ID: "inbox_twin", Kind: assistantwire.AssistantMigrationInboxTwin, Resource: "inbox.agent.machine",
			Selected: true, Status: assistantwire.AssistantMigrationPending, Before: before,
		})
	}
	ids := make([]string, 0, len(plan.Conversations))
	for _, item := range plan.Conversations {
		if item.Selected && selectableStatus(item.Status) {
			ids = append(ids, string(item.ID))
		}
	}
	for start, index := 0, 0; start < len(ids); start, index = start+conversationBatchSize, index+1 {
		end := min(start+conversationBatchSize, len(ids))
		chunk := append([]string(nil), ids[start:end]...)
		required := false
		for _, item := range plan.Conversations {
			if item.Required && containsString(chunk, string(item.ID)) {
				required = true
				break
			}
		}
		b.Steps = append(b.Steps, &step{
			ID: fmt.Sprintf("conversation-batch-%d", index+1), Kind: assistantwire.AssistantMigrationConversation,
			Resource: "conversations", Resources: chunk, Selected: true, Required: required,
			Status: assistantwire.AssistantMigrationPending,
		})
	}
	b.Steps = append(b.Steps, &step{
		ID: "default-machine", Kind: assistantwire.AssistantMigrationDefaultMachine, Resource: "default_machine",
		Selected: true, Required: true, Status: assistantwire.AssistantMigrationPending,
		Before: mustJSON(snapshots.DefaultRaw), After: mustJSON(string(plan.Target.MachineID)),
	})
	return b, nil
}

func mustJSON(value string) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func decodeMachineSnapshot(raw json.RawMessage) (string, error) {
	var value string
	if len(raw) == 0 {
		return "", errorsNew("missing machine snapshot")
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("decode machine snapshot: %w", err)
	}
	return value, nil
}

// errorsNew keeps snapshot validation wording in one place without introducing a named primitive type.
func errorsNew(text string) error {
	return &snapshotError{text: text}
}

type snapshotError struct{ text string }

func (e *snapshotError) Error() string { return e.text }
