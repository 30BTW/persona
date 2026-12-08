package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// Side chats keep their own history and use their source conversation's authority for Persona tools. Task origins,
// supervision, Agent answers and owner approvals therefore belong to one conversation. The default read-only
// behavior is an instruction to the model, with the source's ordinary permission checks.

// Autonomous orchestration checks still distinguish a direct side caller from verified source authority.
func (s *Service) isAsideModelCall(ctx context.Context, machine, session, originHint string) bool {
	if originHint == OriginAside || toolSetOf(ctx) == "aside" {
		return true
	}
	aside, known := s.asideOrigin(ctx, machine, session)
	return aside || !known
}

// asideOrigin reads whether conversation id on machine is a side chat from the origin book, and its parent's public
// id. known is false only while the book cannot be read.
func (s *Service) asideOrigin(ctx context.Context, machine, id string) (aside, known bool) {
	_, aside, known = s.asideParent(ctx, machine, id)
	return aside, known
}

// asideParent is the conversation side chat id was opened from (its origin_ref), when id is one.
func (s *Service) asideParent(ctx context.Context, machine, id string) (parent string, aside, known bool) {
	if id == "" {
		return "", false, true
	}
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return "", false, false
	}
	o := b.m[id]
	if o == nil || o.Origin != OriginAside {
		return "", false, true
	}
	if machine != "" && o.MachineID != "" && !s.sameMachine(machine, o.MachineID) {
		return "", false, true
	}
	return o.Ref, true, true
}

// isAside: conversation id is a side chat as far as the book tells (false while it cannot be read; the tool policy
// above treats that case on its own).
func (s *Service) isAside(ctx context.Context, id string) bool {
	_, aside, _ := s.asideParent(ctx, "", id)
	return aside
}

// asideAuthority uses only the manager's recorded source, never a parent supplied by the model. Unregistered sides
// and unreadable origins wait for recovery instead of acting as independent assistants.
func (s *Service) asideAuthority(ctx context.Context, machine, session, originHint string) (string, bool, error) {
	parent, aside, known := s.asideParent(ctx, machine, session)
	if !known || !aside && (originHint == OriginAside || toolSetOf(ctx) == "aside") {
		return "", false, errors.New("the side chat's source could not be verified")
	}
	if !aside {
		return session, false, nil
	}
	if parent == "" || parent == session {
		return "", false, errors.New("the side chat has no valid source conversation")
	}
	if _, nested, readable := s.asideParent(ctx, machine, parent); !readable || nested {
		return "", false, errors.New("the side chat's source is unavailable")
	}
	if err := s.conversationAvailable(ctx, machine, parent); err != nil {
		return "", false, err
	}
	return parent, true, nil
}

type asideCallerKey struct{}

type asideCallerRef struct{ session, source string }

// asideSourceContext preserves the exact live permission proof and the side where the owner actually requested work.
func asideSourceContext(ctx context.Context, side, parent, name string, args json.RawMessage) context.Context {
	proof := devicewire.SourcePermissionFrom(ctx)
	if proof.Matches(side, name, args) {
		proof.Session = parent
	} else {
		proof.Session = ""
	}
	ctx = devicewire.WithSourcePermission(context.WithValue(ctx, toolSetKey{}, ""), proof)
	return context.WithValue(ctx, asideCallerKey{}, asideCallerRef{session: side, source: parent})
}
