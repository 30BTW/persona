package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/rpc"
)

// segmentTurnRefusal is why a segment's turn cannot be interrupted now, a closed set with one constructor per value
// (docs/server/architecture.md "Closed sets and lifecycles"). It is comparable. The zero segmentTurnRefusal is
// segmentNoRefusal. Its code is the reason on the wire and the refusal's RPC error code.
type segmentTurnRefusal struct{ code string }

// segmentBusy is a conversation busy with something else (typing, compaction, a held write).
func segmentBusy() segmentTurnRefusal {
	return segmentTurnRefusal{code: nodeassistant.W122InterruptCodeBusy}
}

// segmentInterruptUnknown is an interrupt sent whose outcome the node could not confirm.
func segmentInterruptUnknown() segmentTurnRefusal {
	return segmentTurnRefusal{code: nodeassistant.W122InterruptCodeUnknown}
}

// refused reports whether r refuses the interrupt (any value but segmentNoRefusal).
func (r segmentTurnRefusal) refused() bool { return r.code != "" }

// MarshalJSON writes the reason as the wire's string.
func (r segmentTurnRefusal) MarshalJSON() ([]byte, error) { return json.Marshal(r.code) }

type segmentTurnState struct {
	Status    string             `json:"status"`
	TurnID    string             `json:"turn_id,omitempty"`
	ExpiresAt *time.Time         `json:"expires_at,omitempty"`
	Reason    segmentTurnRefusal `json:"reason,omitzero"`
}

func (n *Node) segmentHasInteraction(id string) bool {
	return n.hasPendingInteraction(id) || n.activeAskTable().Active(id)
}

func w122RootTurnState(st nodeassistant.W122InterruptTurnState) segmentTurnState {
	return segmentTurnState{
		Status:    st.Status(),
		TurnID:    st.TurnID(),
		ExpiresAt: st.ExpiresAt(),
		Reason:    segmentTurnRefusal{code: st.Reason().Code()},
	}
}

func (n *Node) segmentTurn(id string) (*nodeassistant.CodexConn, segmentTurnState) {
	conn, state := nodeassistant.W122SegmentTurn(w122InterruptDeps{SegmentReader: n.state, w122SegmentDeps: w122SegmentDeps{n}}, id)
	return conn, w122RootTurnState(state)
}

func (state segmentTurnState) refusal(ctx context.Context, code segmentTurnRefusal) error {
	state.Reason = code
	delivered := deliveredNone
	if code == segmentInterruptUnknown() {
		delivered = deliveredUnknown
	}
	data, _ := json.Marshal(struct {
		segmentTurnState
		Delivered string `json:"delivered"`
	}{state, delivered})
	key := code.code
	if code == segmentBusy() {
		key = "busy"
	}
	return &rpc.Error{Code: code.code, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments."+key), Data: data}
}

// Segment interruption is independent of session.interrupt. It cannot stop a process, cancel a scheduled follow-up,
// or clean a thread's terminals. Only a locally owned Codex thread currently exposes a native turn identity here.
func (n *Node) assistantSegmentTurn(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	value, err := nodeassistant.W122SegmentInterrupt(w122InterruptDeps{SegmentReader: n.state, w122SegmentDeps: w122SegmentDeps{n}}, ctx, method, raw, n.checkLiveAssistantDir)
	if err != nil {
		return nil, err
	}
	if state, ok := value.(nodeassistant.W122InterruptTurnState); ok {
		return w122RootTurnState(state), nil
	}
	return value, nil
}

// w122InterruptDeps adapts node process/runtime lookup and the root rpc refusal
// encoding to the assistant subpackage interrupt ports.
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
func (d w122InterruptDeps) W122InterruptAgyOpenHeld(id string) bool {
	_, _, held := d.n.agyOpenIn(id)
	return held
}
func (d w122InterruptDeps) W122InterruptRefusalError(ctx context.Context, state nodeassistant.W122InterruptTurnState, code nodeassistant.W122InterruptRefusal) error {
	return w122RootTurnState(state).refusal(ctx, segmentTurnRefusal{code: code.Code()})
}
