package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Wave 12-2 segment fence, receipt and launcher-resolution decisions. The
// node root keeps the state store, execution locks and map mutation; these
// rules run behind the W122Segment* ports.

// W122SegmentRefusalDeps constructs the node's coded refusal.
type W122SegmentRefusalDeps interface {
	W122SegmentRefusal(code, message string) error
}

// segmentStaleError turns a stale fence into the original conversation_retired refusal; a current or missing record
// passes without an error.
func segmentStaleError(d W122SegmentRefusalDeps, ctx context.Context, stale bool) error {
	if !stale {
		return nil
	}
	return d.W122SegmentRefusal("conversation_retired", i18n.T(i18n.From(ctx), "rpc-errors.conversation_retired"))
}

// W122SegmentEpochRefusal loads the session fence from the record reader and applies it.
func W122SegmentEpochRefusal(d W122SegmentRefusalDeps, rows SegmentReader, ctx context.Context, id string, epoch int64, restore bool) error {
	if epoch <= 0 || id == "" {
		return nil
	}
	st := rows.SegmentState(id)
	if !st.Found() {
		return nil
	}
	return segmentStaleError(d, ctx, st.Stale(epoch, restore))
}

// W122SegmentSendRefusal applies the fence to a send naming its segment epoch.
func W122SegmentSendRefusal(d W122SegmentRefusalDeps, rows SegmentReader, ctx context.Context, params json.RawMessage) error {
	var p struct {
		SessionID    string `json:"session_id"`
		SegmentEpoch any    `json:"segment_epoch"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return nil
	}
	return W122SegmentEpochRefusal(d, rows, ctx, p.SessionID, SegmentEpochParam(p.SegmentEpoch), false)
}

// W122SegmentMissingGeneration reports that a prepared segment wrote no
// durable generation.
func W122SegmentMissingGeneration(d W122SegmentRefusalDeps, ctx context.Context) error {
	return d.W122SegmentRefusal("missing_generation", i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation"))
}

// W122SegmentShellDeps resolves a shell launcher's engine.
type W122SegmentShellDeps interface {
	W122CodexArgv(launcher string) ([]string, bool)
	W122LauncherProbe(ctx context.Context, launcher string) (proto.LauncherDetail, error)
	W122KnownLauncher(ctx context.Context, name string) bool
	W122AgentKind(name, given string) string
}

// W122SegmentShellAgent resolves the engine of a non-runtime, non-managed, non-external launcher for
// assistant.segment.check. Unlike assistantAgent, unrecognized launcher names still fail closed (empty agent ->
// unknown_engine), while discovered shell/PATH Claude and Codex wrappers stay switchable when a shell probe fails or
// returns no agent.
func W122SegmentShellAgent(d W122SegmentShellDeps, ctx context.Context, launcher string) string {
	if _, ok := d.W122CodexArgv(launcher); ok {
		return "codex"
	}
	if detail, _ := d.W122LauncherProbe(ctx, launcher); detail.Agent != "" {
		return detail.Agent
	}
	if !d.W122KnownLauncher(ctx, launcher) {
		return ""
	}
	if _, ok := d.W122CodexArgv(launcher); ok {
		return "codex"
	}
	return d.W122AgentKind(launcher, "")
}
