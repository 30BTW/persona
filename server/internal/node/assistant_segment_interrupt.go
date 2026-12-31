package node

import (
	"context"
	"encoding/json"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

func (n *Node) segmentHasInteraction(id string) bool {
	return n.hasPendingInteraction(id) || n.activeAskTable().Active(id)
}

// Segment interruption is independent of session.interrupt. It cannot stop a process, cancel a scheduled follow-up,
// or clean a thread's terminals. Only a locally owned Codex thread currently exposes a native turn identity here.
func (n *Node) assistantSegmentTurn(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	return nodeassistant.W122SegmentInterrupt(w122InterruptDeps{SegmentReader: n.state, w122SegmentDeps: w122SegmentDeps{n}}, ctx, method, raw, n.checkLiveAssistantDir)
}

// w122InterruptDeps adapts node process and runtime lookup to the assistant subpackage interrupt ports.
type w122InterruptDeps struct {
	nodeassistant.SegmentReader
	w122SegmentDeps
}

func (d w122InterruptDeps) W122InterruptProcess(id string) (*nodeassistant.Process, bool) {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	return d.n.processes.Session(id), d.n.recoveries().Of(id) != nil
}
func (d w122InterruptDeps) W122InterruptRuntimeSessionID(id string) bool { return runtimeSessionID(id) }
