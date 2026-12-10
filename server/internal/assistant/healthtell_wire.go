package assistant

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/trackdispatch"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Tell Health's side of the root package (#7891, internal/assistant/healthtell): the component on first use, the Host
// it reaches the rest of the assistant through, the failure push with its card source, and the routes' name service.go
// calls.

// healthTellRef is the Service's healthTells field: Tell Health, made at its first use.
type healthTellRef = atomic.Pointer[healthtell.Component]

// healthTell is the Service's Tell Health (internal/assistant/healthtell). A Service gets it at its first use, a
// Service a test builds as a literal too, with the idle wake and the free lock the Service's own fields had before the
// move.
func (s *Service) healthTell() *healthtell.Component {
	if c := s.healthTells.Load(); c != nil {
		return c
	}
	s.healthTells.CompareAndSwap(nil, healthtell.New(healthTellHost{s, s, s}))
	return s.healthTells.Load()
}

// healthTellRoutes serves Tell Health's route (service.go).
func (s *Service) healthTellRoutes() { s.healthTell().Routes() }

// healthTellHost is Tell Health's Host: the Service it forwards to, held in a field (platform_host.go says why).
type healthTellHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ healthtell.Host = healthTellHost{}

func (h healthTellHost) AnswerOnly(r *http.Request) bool {
	return r.Header.Get(RoleHeader) == roleAnswer
}

func (h healthTellHost) ClaudeHealthStart(ctx context.Context, machine string) bool {
	return trackdispatch.IsClaudeHealthStart(ctx, h.s.models(), machine, h.s.spaceConversationDispatch(ctx, SpaceHealth))
}

func (h healthTellHost) MachineID(ctx context.Context) string { return h.s.settings(ctx).MachineID }

func (h healthTellHost) NoteReportTurn(session string) { h.s.noteReportTurn(session) }

func (h healthTellHost) SendText(ctx context.Context, ref SessionRef, text, clientMsgID string) error {
	params, err := h.s.SendParams(ctx, SendParams{MachineID: ref.MachineID, SessionID: ref.SessionID,
		Params: map[string]any{"session_id": ref.SessionID, "text": text, "client_msg_id": clientMsgID}})
	if err != nil {
		return err
	}
	return h.s.sendOnce(ctx, ref.MachineID, params)
}

func (h healthTellHost) SendUnknown(err error) bool { return sendUnknown(err) }

func (h healthTellHost) StartUserSignedIn(ctx context.Context, p StartParams) (proto.Session, error) {
	return h.s.startUserWith(ctx, p, h.s.startSignedIn)
}

// TellUnconfirmed's push tags its card source here, where TestAllAssistantPushesTagCardSource reads it.
func (h healthTellHost) TellUnconfirmed(ctx context.Context) {
	lang := h.s.lang(ctx)
	h.s.push(withCard(ctx, cardHealthTellFailed), Notification{Title: i18n.T(lang, "push.health_title"), Body: i18n.T(lang, "push.health_tell_unconfirmed"), Track: SpaceHealth})
}

func (h healthTellHost) TrainingChatOpen(ctx context.Context, machine, session string) bool {
	if h.s.conversationAvailable(ctx, machine, session) != nil {
		return false
	}
	_, ok := h.s.schedule().TaskSourceCwd(ctx, schedule.Task{Space: SpaceHealth, MachineID: machine, SessionID: session})
	return ok
}

func (h healthTellHost) UserSpoke(ctx context.Context, ref SessionRef) { h.s.UserSpoke(ctx, ref) }
