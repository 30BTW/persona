package ownerwords

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// The lines typed into the Agents' sessions on a computer (step 3 of #22393): the node reports each user line its
// Agents' transcripts gain (assistantwire.MethodOwnerLines, #22405), with what it saw of the sender, once the manager
// asks for them (NodeConfigureCall); the manager judges each with owner_messages' rule (source.ReportedLine) and keeps
// the owner's own, owner_typed, in the queue (channel terminal, evidence rule node_report).

// errNoQueue: the manager has no queue to keep the lines in (no database): the node keeps them and sends them again.
var errNoQueue = errors.New("owner words: no queue to keep the lines in")

// NodeLines takes a batch machine's node reported (params, an assistantwire.OwnerLinesRequest): every line is judged and
// the owner's typed ones kept, once each (their place keeps them). It answers how many it took, every line, so the node
// lets them go; it fails, and the node sends the batch again, only when there is nowhere to keep them or the request
// cannot be read. A line the queue refuses is left out and logged, as at arrival.
func (w Words) NodeLines(ctx context.Context, machine string, params json.RawMessage) (assistantwire.OwnerLinesResponse, error) {
	var req assistantwire.OwnerLinesRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return assistantwire.OwnerLinesResponse{}, fmt.Errorf("%s: %w", assistantwire.MethodOwnerLines, err)
	}
	if len(req.Lines) > assistantwire.OwnerLinesBatchMax {
		return assistantwire.OwnerLinesResponse{}, fmt.Errorf("%s: %d lines, at most %d", assistantwire.MethodOwnerLines, len(req.Lines), assistantwire.OwnerLinesBatchMax)
	}
	st := w.store()
	if st == nil {
		return assistantwire.OwnerLinesResponse{}, errNoQueue
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	for _, l := range req.Lines {
		src, _, skip := source.ReportedLine(l)
		if skip || src != source.OwnerTyped || l.SessionID == "" || l.Item == "" || l.At.IsZero() {
			continue
		}
		w.put(ctx, st, utteranceadapt.Record{At: l.At, Channel: string(modapi.OwnerUtteranceChannelTerminal),
			Source: string(modapi.OwnerUtteranceSourceOwnerTyped), Machine: machine, Session: l.SessionID.String(),
			Item: string(l.Item), TabTitle: l.Tab, Directory: l.Cwd, ConversationTitle: l.Title, Text: l.Text},
			modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleNodeReport})
	}
	return assistantwire.OwnerLinesResponse{Taken: len(req.Lines)}, nil
}

// nodeAnnouncer is the devices' record of what a node said it can do.
type nodeAnnouncer interface {
	NodeAnnounced(id, capability string) bool
}

// NodeConfigureCall is a new connection's partial node.configure that asks machine's node for its Agents' lines
// (assistantwire.ManagerFeatureOwnerLines), when the node announced it can send them (nodeproto.OwnerLines) and the
// manager has a queue; none otherwise. nodes is the devices' layer.
func (w Words) NodeConfigureCall(machine string, nodes any) (devicewire.NodeCall, bool) {
	a, ok := nodes.(nodeAnnouncer)
	if !ok || w.store() == nil || !a.NodeAnnounced(machine, nodeproto.OwnerLines) {
		return devicewire.NodeCall{}, false
	}
	raw, err := json.Marshal(map[string][]string{"manager_features": {assistantwire.ManagerFeatureOwnerLines}})
	if err != nil {
		return devicewire.NodeCall{}, false
	}
	return devicewire.NodeCall{MachineID: machine, Method: "node.configure", Params: raw}, true
}
