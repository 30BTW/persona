package node

import (
	"context"
	"maps"

	"github.com/nwverse/persona/server/internal/node/resident/ownerlines"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() { // a node method of no session's
	nodeRPC(proto.MethodSessionsSenders, func(n *Node, ctx context.Context, req proto.SendersRequest) (proto.SendersResult, error) {
		return n.ownerLines.Senders(ctx, req)
	})
}

// ownerLineNode answers what the owner-line report and the sender matcher ask of the node.
type ownerLineNode struct{ n *Node }

// Echoed looks for a send the node still waits for first, as the hub's echo check does (readEcho), on the session's own
// reader.
func (o ownerLineNode) Echoed(session string, items []proto.Item) []proto.Item {
	n := o.n
	if !n.echoes.Known(session) {
		return items
	}
	if _, waiting := n.echoes.WaitingFrom(session, transcriptindex.EchoInTranscript); waiting {
		if f, err := n.file(session); err == nil && n.refresh(session, f) == nil {
			n.echoed(session, f, nil)
		}
	}
	return n.echoes.Tag(session, transcriptindex.EchoInTranscript, items)
}

func (o ownerLineNode) TranscriptDirs() (projects, codexHomes []string) {
	return o.n.projectDirs(), []string{o.n.codexHome(), o.n.legacyCodexHome()}
}

// ownerLinePoll answers what the report asks of the sessions one list pass found.
type ownerLinePoll struct {
	n    *Node
	pass *listRound
}

func (p ownerLinePoll) Visible(list []proto.Session) map[string]bool {
	if !p.n.personaStartedSessionsOnly.Load() {
		return nil
	}
	visible := map[string]bool{}
	for _, s := range p.n.visibleSessions(list) {
		visible[s.SessionID] = true
	}
	return visible
}

func (p ownerLinePoll) IsAssistant(id string) bool { return p.n.isAssistantSessionIn(id, p.of(id)) }

func (p ownerLinePoll) Transcript(id string) string { return p.n.transcriptPathIn(id, p.of(id)) }

// of is the pass that observed id: a carried-forward row has no current transcript observation in this one.
func (p ownerLinePoll) of(id string) *listRound {
	if p.pass.codexFacts().rowUnavailable(id) {
		return nil
	}
	return p.pass
}

func (p ownerLinePoll) OneShots() ownerlines.OneShots {
	n := p.n
	unlisted, projects := n.runtimes.unlistedTranscripts(), n.personaProjectDirs()
	n.mu.Lock()
	forked := maps.Clone(n.forked)
	n.mu.Unlock()
	return ownerlines.NewOneShots(unlisted, forked, projects, n.state)
}
