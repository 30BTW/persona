package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

type retainedStateHead struct {
	Cwd        string `json:"cwd"`
	Launcher   string `json:"launcher"`
	Tasks      []any  `json:"tasks"`
	Compaction *struct {
		State string `json:"state"`
	} `json:"compaction"`
}

// ObserveRetainedInventory checks retained session records for unresolved work, observes their assistant child trees,
// and returns the same digest over the raw retained records and observed children.
func ObserveRetainedInventory(ctx context.Context, target nodeclient.UpdateInventoryTarget,
	states map[string]json.RawMessage, isCodex func(id, launcher string) bool,
	subagentDir func(id string) string) (string, error) {
	children := map[string]any{}
	for id, raw := range states {
		var head retainedStateHead
		if err := json.Unmarshal(raw, &head); err != nil {
			return "", err
		}
		if len(head.Tasks) > 0 || head.Compaction != nil &&
			head.Compaction.State != "done" && head.Compaction.State != "failed" {
			return "", fmt.Errorf("retained background or compaction completion is unresolved: session=%s", id)
		}
		if !identity.IsAssistantDirOf(head.Cwd, target.Manager) {
			continue
		}
		if isCodex(id, head.Launcher) {
			continue
		}
		directory := subagentDir(id)
		if directory == "" {
			return "", errors.New("retained assistant child inventory path unavailable")
		}
		observed, err := ObserveUpdateSubagentTree(ctx, directory)
		if err != nil {
			return "", err
		}
		for _, child := range observed {
			if child.Running {
				return "", fmt.Errorf("retained subagent completion is unresolved: session=%s child=%s", id, child.ID)
			}
		}
		children[id] = observed
	}
	return UpdateDigest(struct {
		States   map[string]json.RawMessage
		Children map[string]any
	}{states, children}), ctx.Err()
}
