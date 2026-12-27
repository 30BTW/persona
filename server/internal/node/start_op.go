package node

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() {
	nodeRPC(proto.MethodStartStatus, (*Node).startStatus)
	nodeRPC(devicewire.MethodResumeSessionOnce, (*Node).resumeSessionOnce)
}

func (n *Node) resumeSessionOnce(ctx context.Context, raw json.RawMessage) (any, error) {
	return n.switches().starts.Resume(ctx, n.dir, raw, func(raw json.RawMessage) (any, error) { return n.handleMethod(ctx, "session.start", raw) })
}

// The state behind Node.startOps and Node.workspaceStarts is sessionexec's; this file reads and writes the session records.
type (
	startOpLog          = sessionexec.StartOps
	workspaceStartGuard = sessionexec.Queue
)

// beginStartOp guards a new-Agent start carrying opID against duplicates on this node (#10674). If a session for opID
// already exists (in memory or loaded from state.load), existing is returned and no new start should run. Otherwise finish
// must be called with the started session (or nil if the start failed, which releases opID for retry).
func (n *Node) beginStartOp(ctx context.Context, opID string) (existing *proto.Session, finish func(*proto.Session), err error) {
	if err := n.state.loaded(ctx); err != nil {
		return nil, nil, err
	}
	existing, end, err := n.startOps.Begin(ctx, opID, func() (proto.Session, bool) {
		sid, st, ok := n.state.byStartOp(opID)
		if !ok {
			return proto.Session{}, false
		}
		return n.reconciledSession(sid, st), true
	})
	if end == nil {
		return existing, nil, err
	}
	return nil, func(s *proto.Session) {
		n.recordStartOpState(s, opID) // before a waiting call or start.status reads the end
		end(s)
	}, nil
}

func (n *Node) reconciledSession(sid string, st sessionState) proto.Session {
	if rec := n.starts.get(sid); rec != nil && rec.session.SessionID != "" {
		return rec.session
	}
	return proto.Session{
		SessionID: sid,
		Launcher:  st.Launcher,
		Cwd:       st.Cwd,
		Status:    proto.StatusIdle,
	}
}

// recordStartOpState persists opID on the started session's state record so start.status still finds it after a node
// restart (#10674).
func (n *Node) recordStartOpState(s *proto.Session, opID string) {
	if n.state == nil || s == nil || s.SessionID == "" || opID == "" {
		return
	}
	updated := n.state.update(s.SessionID, func(v *sessionState) bool {
		if v.StartOpID == opID {
			return false
		}
		if v.StartOpID == "" {
			v.StartOpID = opID
			return true
		}
		return false
	})
	if !updated {
		n.state.put(s.SessionID, sessionState{
			Launcher:  s.Launcher,
			Cwd:       s.Cwd,
			StartedAt: time.Now().UTC(),
			StartOpID: opID,
		})
	}
}

// startRequestStatus is what the start receipts say of key, with the session this node's state says a start with key
// opened.
func (n *Node) startRequestStatus(ctx context.Context, key proto.StartIdempotencyKey) (proto.StartStatus, error) {
	return n.switches().starts.Status(ctx, n.dir, key, func(ctx context.Context) (string, bool, error) {
		if err := n.state.loaded(ctx); err != nil {
			return "", false, err
		}
		sid, _, ok := n.state.byStartOp(string(key))
		return sid, ok, nil
	})
}

// startStatus answers proto.MethodStartStatus ("start.status"): whether a new-Agent start carrying op_id already
// started, is currently in flight, or is unknown on this node.
func (n *Node) startStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	var p proto.StartStatusParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpc.Error{Code: "invalid_params", Message: "start.status: " + err.Error()}
		}
	}
	if p.IdempotencyKey != "" {
		return n.startRequestStatus(ctx, p.IdempotencyKey)
	}
	opID := strings.TrimSpace(p.OpID.String())
	if opID == "" {
		return nil, &rpc.Error{Code: "invalid_params", Message: "start.status: op_id is required"}
	}
	key := proto.StartIdempotencyKey(opID)
	if issued, err := key.IssuedAt(); err == nil {
		status, err := n.startRequestStatus(ctx, key)
		if err != nil || status.State == proto.StartStatusUnknown && time.Since(issued) >= proto.StartIdempotencyKeep {
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		return status, nil
	}
	if err := n.state.loaded(ctx); err != nil {
		return nil, err
	}
	sid, running := n.startOps.State(opID)
	if running {
		return proto.StartStatus{State: proto.StartStatusPending}, nil
	}
	if sid == "" {
		sid, _, _ = n.state.byStartOp(opID)
	}
	if sid != "" {
		return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sid)}, nil
	}
	return proto.StartStatus{State: proto.StartStatusUnknown}, nil
}

// beginWorkspaceStart prevents two concurrent exclusive task starts from entering runtime/terminal launch simultaneously
// for the same normalized workspace directory (#21106). release is called once.
func (n *Node) beginWorkspaceStart(cwd string) (release func(), ok bool) {
	if cwd = strings.TrimSpace(cwd); cwd == "" {
		return func() {}, true
	}
	return n.workspaceStarts.TryTake(realPath(filepath.Clean(cwd)))
}

// liveSessionInWorkspace reports whether a live non-assistant session already
// runs in the exact normalized workspace directory cwd (#21106).
func (n *Node) liveSessionInWorkspace(cwd string) (proto.Session, bool) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return proto.Session{}, false
	}
	key := realPath(filepath.Clean(cwd))
	if n.runtimes != nil {
		for _, row := range n.runtimes.appendSessions(nil) {
			if row.Assistant || row.Archived || row.StartError != "" ||
				row.Status == proto.StatusOffline || row.Status == proto.StatusInterrupted ||
				row.ReadOnlyReason == stoppedReason || strings.TrimSpace(row.Cwd) == "" {
				continue
			}
			if realPath(filepath.Clean(row.Cwd)) == key {
				return row, true
			}
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for sid, a := range n.agents {
		if a.AgentStatus == proto.StatusOffline {
			continue
		}
		for _, dir := range []string{a.ForegroundCwd, a.Cwd} {
			if strings.TrimSpace(dir) != "" && realPath(filepath.Clean(dir)) == key {
				return proto.Session{
					SessionID: sid,
					Cwd:       cmp.Or(a.ForegroundCwd, a.Cwd),
					Agent:     a.Agent,
					Status:    a.AgentStatus,
				}, true
			}
		}
	}
	return proto.Session{}, false
}
