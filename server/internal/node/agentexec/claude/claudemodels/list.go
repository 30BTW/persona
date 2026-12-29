package claudemodels

import (
	"encoding/json"
	"errors"
	"io"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/proto"
)

// List asks a headless claude (stream-json both ways) for the models of its /model menu.
func List(w io.Writer, r io.Reader) ([]proto.AgentModel, error) {
	req := `{"type":"control_request","request_id":"persona-models","request":{"subtype":"initialize"}}` + "\n"
	if _, err := io.WriteString(w, req); err != nil {
		return nil, err
	}
	var models []struct {
		Value           string   `json:"value"`
		ResolvedModel   string   `json:"resolvedModel"`
		DisplayName     string   `json:"displayName"`
		Description     string   `json:"description"`
		SupportsEffort  bool     `json:"supportsEffort"`
		SupportedEffort []string `json:"supportedEffortLevels"`
	}
	err := catalogsupport.JSONLines(r, func(line []byte) (bool, error) {
		var msg struct {
			Type     string `json:"type"`
			Response struct {
				Subtype   string          `json:"subtype"`
				RequestID string          `json:"request_id"`
				Error     string          `json:"error"`
				Response  json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(line, &msg) != nil || msg.Type != "control_response" || msg.Response.RequestID != "persona-models" {
			return false, nil
		}
		if msg.Response.Subtype == "error" {
			return true, errors.New(msg.Response.Error)
		}
		var body struct {
			Models json.RawMessage `json:"models"`
		}
		if err := json.Unmarshal(msg.Response.Response, &body); err != nil {
			return true, err
		}
		if len(body.Models) == 0 || string(body.Models) == "null" {
			return true, errors.New("这个版本的 Claude Code 不提供模型列表，升级后再试")
		}
		return true, json.Unmarshal(body.Models, &models)
	})
	if err != nil {
		return nil, err
	}
	out := make([]proto.AgentModel, 0, len(models))
	seen := map[string]bool{}
	for _, m := range models {
		// An id listed again is left out, the first stays: Claude Code lists "default" twice when its settings say
		// "model": "default", and the Android panel closed on two rows of one model (#9998).
		if m.Value == "" || seen[m.Value] {
			continue
		}
		seen[m.Value] = true
		a := proto.AgentModel{ID: m.Value, Name: m.DisplayName, Description: m.Description, Default: m.Value == "default"}
		if m.ResolvedModel != m.Value {
			a.Resolved = m.ResolvedModel
		}
		if a.Name == "" {
			a.Name = m.Value
		}
		if m.SupportsEffort {
			// Only the levels a start takes (node.validModes); the order is the CLI's, weakest first.
			for _, e := range m.SupportedEffort {
				if slices.Contains(proto.EffortLevels, e) {
					a.Efforts = append(a.Efforts, e)
				}
			}
		}
		out = append(out, a)
	}
	return out, nil
}
