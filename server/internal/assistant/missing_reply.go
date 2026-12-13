package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/missingreply"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// firstReplySendID is an internal ledger key. The first input can be vouched for by the
// hub's start request even though the node intentionally assigns it no client message ID.
const firstReplySendID = assistantwire.FirstMessageIDPrefix + "answer-again"

// The missing reply recovery's side of the root package (#7891, internal/assistant/missingreply): the component on
// each use, the forwarders spawned.go, start.go and fleet_sessions.go still call, and the Host it reaches the rest of
// the assistant through.

// missingReply is the Service's missing reply recovery (internal/assistant/missingreply). It holds no state of its own
// (the inputs it arbitrates are settings), so each use makes it on the Service, a Service a test builds as a literal
// too.
func (s *Service) missingReply() *missingreply.Component {
	return missingreply.New(missingReplyHost{s, s, s})
}

// recoverMissingReply looks at machine's settled conversation sess for a reply its turn left out (spawned.go).
func (s *Service) recoverMissingReply(ctx context.Context, machine string, sess proto.Session) {
	s.missingReply().Recover(ctx, machine, sess)
}

// rememberReplyInput records the owner's vouched app input id of machine's conversation sid (start.go).
func (s *Service) rememberReplyInput(ctx context.Context, machine, sid, id string, received time.Time) {
	s.missingReply().RememberInput(ctx, machine, sid, id, received)
}

// recheckMissingReplies looks again at machine's conversations with a recent recorded input (fleet_sessions.go): one
// recorded within relay_drain.go's ownerTurnMax, read by the caller before the goroutine (a test's cleanup restores it).
func (s *Service) recheckMissingReplies(ctx context.Context, machine string, list []proto.Session, within time.Duration) {
	s.missingReply().Recheck(ctx, machine, list, within)
}

// missingReplyHost is the recovery's Host: the Service it forwards to, held in a field (platform_host.go says why).
type missingReplyHost struct {
	platform.Base
	platform.SessionLookup
	s *Service
}

var _ missingreply.Host = missingReplyHost{}

func (h missingReplyHost) AfterSettle(ctx context.Context, settled func(context.Context, string, string), machine, sid string) {
	h.s.afterSettle(ctx, settled, machine, sid)
}

func (h missingReplyHost) AppendFeedOnce(ctx context.Context, id, conversation, kind, ref string, body any) (bool, error) {
	return h.s.appendFeedOnce(ctx, id, conversation, kind, ref, body)
}

func (h missingReplyHost) HeldBy(ctx context.Context, machine, session string) *proto.Interaction {
	return h.s.heldBy(ctx, machine, session)
}

func (h missingReplyHost) HistorySource(ctx context.Context, machine, method string, params, out any) error {
	return h.s.historySource(ctx, machine, method, params, out)
}

func (h missingReplyHost) QueuedFor(id string) int { return h.s.queuedFor(id) }

// SendParams is start.go's sendParams, never the exported SendParams, which marks an app's message as the owner's.
func (h missingReplyHost) SendParams(ctx context.Context, p SendParams) (map[string]any, error) {
	return h.s.sendParams(ctx, p)
}

func (h missingReplyHost) ClaimReply(sid string, owner proto.Item) bool {
	return h.s.humanSent.claimReply(sid, owner)
}
