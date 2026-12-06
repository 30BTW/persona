package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func creationFailureReason(err error) string {
	if err == nil {
		return ""
	}
	var re *rpc.Error
	code := ""
	if errors.As(err, &re) {
		code = re.Code
	}
	return devicewire.ClassifyCreationFailureCode(
		code,
		errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, context.Canceled),
		errors.Is(err, rpc.ErrClosed) || errors.Is(err, rpc.ErrDropped),
	)
}

// creationResult covers synchronous terminal, async registration, launcher
// runtimes and engine runtimes. Resume never establishes new ownership.
func (n *Node) creationResult(s *proto.Session, err error, resume, creation, incarnation string, spaces ...*taskSpace) (any, error) {
	return n.creationResultWithTodo(s, err, resume, creation, incarnation, "", spaces...)
}

// creationResultWithTodo persists an opaque sharing creation receipt and/or an
// assistant to-do correlation ID in one atomic state update. Resume never
// establishes new ownership or to-do correlation.
func (n *Node) creationResultWithTodo(s *proto.Session, err error, resume, creation, incarnation, todoCreationID string, spaces ...*taskSpace) (any, error) {
	if err == nil && s != nil && !s.Starting && s.PaneID != "" && !s.Assistant {
		n.recordRunning(s.SessionID)
	}
	out := map[string]any{"session": s}
	if len(spaces) > 0 {
		withTaskSpaceReply(out, spaces[0])
	}
	result, id := "start_failed", ""
	if s != nil {
		id = s.SessionID
	}
	wantReceipt := creation != "" && incarnation != ""
	wantTodo := todoCreationID != ""
	if err != nil || s == nil || resume != "" || (!wantReceipt && !wantTodo) {
		if err == nil && s != nil {
			result = "identity_missing"
			switch {
			case resume != "":
				result = "resume_skipped"
			case creation == "" && incarnation == "":
				result = "receipt_not_requested"
			}
		}
		devicewire.ShareCreationLogWithReason(n.logf, id, "node_receipt", result, creationFailureReason(err))
		return out, err
	}
	state, ok := n.state.get(s.SessionID)
	if wantReceipt && ok && state.CreationID != "" && (state.CreationID != creation || state.Incarnation != incarnation) {
		devicewire.ShareCreationLog(n.logf, id, "node_receipt", "identity_conflict")
		return out, err
	}
	if !ok {
		state = sessionState{Launcher: s.Launcher, Cwd: s.Cwd, StartedAt: time.Now().UTC()}
	}
	if wantReceipt {
		state.CreationID, state.Incarnation = creation, incarnation
	}
	if wantTodo && state.TodoCreationID == "" {
		state.TodoCreationID = todoCreationID
	}
	persistAvailable := n.state.put(s.SessionID, state)
	s.SetCreationID(cmp.Or(state.TodoCreationID, legacyTodoCreationID(state.CreationID)))
	if !wantReceipt {
		result = "identity_missing"
		if creation == "" && incarnation == "" {
			result = "receipt_not_requested"
		}
		devicewire.ShareCreationLogWithReason(n.logf, id, "node_receipt", result, "")
		return out, nil
	}
	result = "state_updated"
	if !persistAvailable {
		result = "persist_unavailable"
	}
	devicewire.ShareCreationLog(n.logf, id, "node_receipt", result)
	out["creation_id"], out["incarnation"] = creation, incarnation
	return out, nil
}

func (n *Node) isAssistantShareSession(sessionID, runtimeTranscript, path string) bool {
	if n.isAssistantSession(sessionID) || n.ownedAssistantSource(sessionID) {
		return true
	}
	if runtimeTranscript != "" && (n.isAssistantSession(runtimeTranscript) || n.ownedAssistantSource(runtimeTranscript)) {
		return true
	}
	if s, _, ok := n.runtimes.rowOf(sessionID); ok && (s.Assistant || identity.IsAssistantDir(s.Cwd)) {
		return true
	}
	return path != "" && compat.IsAssistantTranscript(path)
}

func (n *Node) shareProjection(ctx context.Context, params json.RawMessage) (devicewire.ShareProjection, error) {
	var p devicewire.ShareProjectionRequest
	if err := json.Unmarshal(params, &p); err != nil {
		return devicewire.ShareProjection{}, err
	}
	deny := func(reason string) (devicewire.ShareProjection, error) {
		return devicewire.ShareProjection{Reason: reason, Messages: []devicewire.ShareProjectionMessage{}}, nil
	}
	sessionID := string(p.SessionID)
	runtimeTranscript := n.runtimes.transcriptOf(sessionID)
	if n.isAssistantShareSession(sessionID, runtimeTranscript, "") {
		return deny("source_unsupported")
	}
	_, codex := n.codexSource(sessionID)
	if p.Incarnation == "" || (!validID(sessionID) && !codex && runtimeTranscript == "") {
		return deny("source_unsupported")
	}
	if state, ok := n.state.get(sessionID); ok && state.Incarnation != "" {
		if p.Inspect {
			p.Incarnation = state.Incarnation
		} else if state.Incarnation != p.Incarnation {
			return deny("source_changed")
		}
	}
	// Runtime-native Claude transcripts use the same complete schema-backed
	// source. Runtime Item streams alone have no complete checkpoint contract.
	path := n.transcriptPath(sessionID)
	if path == "" {
		return deny("source_incomplete")
	}
	if n.isAssistantShareSession(sessionID, runtimeTranscript, path) {
		return deny("source_unsupported")
	}
	return transcript.CaptureShareProjection(ctx, path, p.Incarnation, p.Previous)
}
