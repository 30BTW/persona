package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type SegmentTitleKey struct{}
type segmentCall func(context.Context, string, json.RawMessage) (any, error)

func preparedWorkspaceReply(id string) (any, error) {
	if !strings.HasPrefix(id, "agy-") || !nodeclient.ValidSessionID(strings.TrimPrefix(id, "agy-")) {
		return nil, errors.New("invalid workspace session")
	}
	return map[string]any{"session_id": id, "prepared": true, "empty_prepare": proto.WorkspaceEmptyPrepare}, nil
}

// Without an explicit version this RPC remains a read-only receipt query.
func workspaceInput(ctx context.Context, p map[string]any, id, client string, state *record.Store, call segmentCall, acceptedInput func(string, string) bool, ownerPath func(string) bool) (any, error) {
	operation, _ := p["operation_id"].(string)
	launcher, _ := p["launcher"].(string)

	if p["empty_prepare"] != proto.WorkspaceEmptyPrepare || !strings.HasPrefix(operation, "workspace:") || p["segment_epoch"] != float64(1) || p["resume_only"] != true {
		return nil, errors.New("invalid workspace input")
	}
	if err := state.Loaded(ctx); err != nil {
		return nil, err
	}
	st, ok := state.Get(id)
	if !ok || st.SegmentOperation() != operation || !st.RuntimeAssistant() || st.Launcher() != launcher || st.Cwd() != p["cwd"] || !ownerPath(st.Cwd()) {
		return nil, errors.New("workspace segment changed")
	}
	if !acceptedInput(id, client) {
		if text, _ := p["text"].(string); strings.TrimSpace(text) == "" || p["guest"] != nil || p["visitor"] == true || p["is_main"] == true || p["new_session_id"] != nil {
			return nil, errors.New("invalid first workspace message")
		}
		delete(p, "operation_id")
		delete(p, "empty_prepare")
		raw, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		if _, err := call(ctx, "assistant.send", raw); err != nil {
			return nil, err
		}
	}
	return map[string]bool{"accepted": acceptedInput(id, client)}, nil
}

// SegmentRequest handles preparation and receipt reconciliation. The caller
// pins a verified local runtime in ctx for the versioned workspace mode.
func SegmentRequest(ctx context.Context, method string, p map[string]any, state *record.Store, call segmentCall, begin func(string) bool, acceptedInput, echo func(string, string) bool, ownerPath func(string) bool) (any, error) {
	if method == "assistant.segment.input" {
		id, _ := p["session_id"].(string)
		client, _ := p["client_msg_id"].(string)
		if id == "" || client == "" {
			return map[string]bool{"accepted": false}, nil
		}
		if _, write := p["empty_prepare"]; write {
			return workspaceInput(ctx, p, id, client, state, call, acceptedInput, ownerPath)
		}
		accepted := acceptedInput(id, client)
		if !accepted {
			accepted = echo(id, client)
		}
		return map[string]bool{"accepted": accepted}, nil
	}
	operation, _ := p["operation_id"].(string)
	launcher, _ := p["launcher"].(string)
	if operation == "" || len(operation) > 128 {
		return nil, errors.New("invalid segment operation")
	}
	if err := state.Loaded(ctx); err != nil {
		return nil, err
	}
	if v, _ := p["visitor"].(bool); v {
		return nil, queueRefusal("visitor_unsupported", "Visitor sessions cannot prepare a conversation segment.", nil)
	}
	_, workspace := p["empty_prepare"]
	if workspace {
		if p["empty_prepare"] != proto.WorkspaceEmptyPrepare || !strings.HasPrefix(operation, "workspace:") {
			return nil, errors.New("workspace preparation unavailable")
		}

		if method == "assistant.segment.prepare" {
			cwd, _ := p["cwd"].(string)
			if !ownerPath(cwd) {
				return nil, errors.New("invalid workspace directory")
			}
			p = map[string]any{"launcher": launcher, "cwd": cwd}
		}
	}
	// A positive persisted receipt can reconcile a lost manager reply. Absence is
	// deliberately unknown after a node restart: it never authorizes a second start.
	if id, ok := state.BySegmentOperation(operation); ok {
		if workspace {
			return preparedWorkspaceReply(id)
		}
		return map[string]any{"session_id": id, "prepared": true}, nil
	}
	if method == "assistant.segment.receipt" {
		return map[string]any{"unknown": true}, nil
	}
	if !begin(operation) {
		return map[string]any{"unknown": true}, nil
	}
	// The preparation API accepts no input. The manager's role policy (supervision_instructions) is kept: the first
	// input after epoch activation carries the same policy, so the prepared process needs no restart, which for a
	// Codex thread with no turn yet would start another thread under a new id.
	title, _ := p["title"].(string)
	if title = strings.TrimSpace(title); title == "" {
		title = "Persona"
	}
	ctx = context.WithValue(ctx, SegmentTitleKey{}, title)
	for _, key := range []string{"title", "text", "prompt", "images", "session_id", "new_session_id", "client_msg_id"} {
		delete(p, key)
	}
	delete(p, "operation_id")
	data, _ := json.Marshal(p)
	result, err := call(ctx, "assistant.send", data)
	if err != nil {
		return nil, err
	}
	out, _ := json.Marshal(result)
	var reply struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(out, &reply) != nil || strings.TrimSpace(reply.SessionID) == "" {
		return nil, errors.New("segment start returned no identity")
	}
	if !state.PrepareSegment(reply.SessionID, operation) {
		return nil, W122SegmentMissingGeneration(ctx)
	}
	if workspace {
		return preparedWorkspaceReply(reply.SessionID)
	}
	return map[string]any{"session_id": reply.SessionID, "prepared": true}, nil
}
