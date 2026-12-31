// Wave 12-3 Codex thread wire builders. The connection owns send state and
// locks; these pure builders construct the app-server input array and the
// native sandbox payload.
package assistant

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// codexInput builds the JSON input array for a Codex turn/steer:
// skills first, then the optional live context, the user text (unless empty
// with no images), and saved local image paths.
func codexInput(live, text string, skills []assistantskills.Entry, imagePaths []string) json.RawMessage {
	input := []map[string]any{}
	for _, skill := range skills {
		input = append(input, map[string]any{"type": "skill", "name": skill.Name, "path": skill.Path})
	}
	if live != "" {
		input = append(input, map[string]any{"type": "text", "text": live, "text_elements": []any{}})
	}
	if strings.TrimSpace(text) != "" || len(imagePaths) == 0 {
		input = append(input, map[string]any{"type": "text", "text": text, "text_elements": []any{}})
	}
	for _, p := range imagePaths {
		input = append(input, map[string]any{"type": "localImage", "path": p})
	}
	b, _ := json.Marshal(input)
	return b
}

// codexTurnPayload projects a native Codex turn policy into the approval
// name and JSON sandbox object.
func codexTurnPayload(policy codex.Turn) (approval string, sandbox json.RawMessage) {
	approval, s := policy.ProjectTurn()
	sandboxMap := map[string]any{"type": s.Type}
	if s.NetworkAccess != nil {
		sandboxMap["networkAccess"] = *s.NetworkAccess
	}
	if s.WritableRoots != nil {
		sandboxMap["writableRoots"] = *s.WritableRoots
		sandboxMap["excludeSlashTmp"] = *s.ExcludeSlashTmp
		sandboxMap["excludeTmpdirEnvVar"] = *s.ExcludeTmpdirEnvVar
	}
	b, _ := json.Marshal(sandboxMap)
	return approval, b
}

// codexTurnParams are turn/start's for a turn whose mode, effort and model are final. roots, nil for none, is the policy
// of the roots a turn held to the write boundary may write.
func codexTurnParams(roots json.RawMessage, thread string, input json.RawMessage, model, effort, mode, memDir string,
	isRouter, writeBoundary bool, permissions codex.ThreadPermissions) (map[string]any, error) {
	params := map[string]any{"threadId": thread, "input": input}
	if isRouter {
		nodekit.ApplyCodexRouterTurn(params)
	} else if approval, sandbox := codexTurnPayload(permissions.ForTurn(mode, memDir)); approval != "" {
		params["approvalPolicy"], params["sandboxPolicy"] = approval, sandbox
	}
	if writeBoundary && !codex.ModeIsReadOnly(mode) { // a read-only turn writes nothing: no roots to look up
		params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
		if len(roots) > 0 {
			params["sandboxPolicy"] = roots
		}
	}
	if model != "" {
		params["model"] = model
	}
	if effort != "" && effort != modelpool.EffortAuto { // auto: the model's own default, which is no effort at all for Codex
		params["effort"] = effort
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var plain map[string]any // as the policy ledger reads it (turnAccepted)
	err = json.Unmarshal(raw, &plain)
	return plain, err
}
