package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/connector"
)

// connectorMainTrack is the main track's name in a connector call's context, as PERSONA_SPACE says it.
const connectorMainTrack = "main"

func (s *Service) connectorCallerRoles(ctx context.Context, machine, session, origin string, mainTrack bool) []string {
	if !mainTrack || session == "" || machine == "" || ctx.Value(asideCallerKey{}) != nil || (origin != "" && origin != OriginUser) ||
		isOutwardReader(ctx) || s.isBackgroundSession(ctx, session) {
		return nil
	}
	o, known := s.originOf(ctx, session)
	if !known || o == nil || o.By != originByStart || o.Origin != OriginUser || o.Ext != "" || o.Visitor || o.DM != "" {
		return nil
	}
	canon := s.canonical(machine)
	if canon == "" || (o.MachineID != "" && !s.sameMachine(canon, o.MachineID)) ||
		!s.schedule().InteractiveConnectorTurn(ctx, machine, session) {
		return nil
	}
	cfg, ok := s.savedSettings(ctx)
	cfg = s.effective(ctx, cfg)
	if !ok || s.isInboxSession(ctx, session) || s.isBackgroundRound(session) ||
		s.outwardReader(ctx, machine, session) || s.autopullReplenishTurnActive(machine, session) {
		return nil
	}
	if session == cfg.Main {
		if !s.sameMachine(canon, cfg.mainRouteMachine()) {
			return nil
		}
	} else if d, found, loaded := s.directions().Snapshot(ctx, session); !loaded || !found || d.EndedAt != nil ||
		d.Outside != nil || d.MachineID == "" || !s.sameMachine(canon, d.MachineID) {
		return nil
	}
	return s.rulebooks().CallerRoles(context.WithValue(ctx, &s.prefs.profile, &cfg), session)
}

func sanitizeOriginDeviceID(raw string) string { return connector.SanitizeOriginDeviceID(raw) }

func (s *Service) setConversationOriginDevice(sid, deviceID string) {
	s.originDevices.Set(sid, deviceID)
}

func (s *Service) clearConversationOriginDevice(sid string) { s.originDevices.Set(sid, "") }

func (s *Service) conversationOriginDevice(sid string) string { return s.originDevices.Get(sid) }

// connectorCallContext is where a connector call from conversation sid comes from (#13246,
// docs/protocol/connector-protocol.md "Call context"): its track, the track's kind, the conversation's
// information categories as a whole (conversationUse), left out when not known (a track the manager cannot tell, a
// store that cannot be read, a turn waiting to be tagged): the connector takes that for sensitive, and the
// hub-authenticated paired device ID that originated the current user turn (if any).
func (s *Service) connectorCallContext(ctx context.Context, sid string) connector.CallContext {
	space, known := s.conversationSpace(ctx, sid)
	if !known {
		return connector.CallContext{}
	}
	out := connector.CallContext{Track: connectorMainTrack, OriginDeviceID: s.conversationOriginDevice(sid)}
	if space != "" {
		out.Track = space
		if e, ok := s.trackEntryOf(ctx, space); ok {
			out.TrackKind = e.Kind
		}
	}
	if info := s.conversationUse(ctx, sid); info.Known {
		out.Categories = append([]string{}, info.Categories...)
	}
	return out
}
