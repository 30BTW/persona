package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/asidepolicy"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Side chats keep their own history and use their source conversation's authority for Persona tools. Task origins,
// supervision, Agent answers and owner approvals therefore belong to one conversation. The default read-only
// behavior is an instruction to the model, with the source's ordinary permission checks.

// Autonomous orchestration checks still distinguish a direct side caller from verified source authority.
func (s *Service) isAsideModelCall(ctx context.Context, machine, session, originHint string) bool {
	if originHint == OriginAside || toolSetOf(ctx) == "aside" {
		return true
	}
	_, aside, known, _ := s.asideParent(ctx, machine, session)
	return aside || !known
}

// asideParent is the conversation side chat id was opened from (its origin_ref), when id is one.
func (s *Service) asideParent(ctx context.Context, machine, id string) (parent string, aside, known, recorded bool) {
	if id == "" {
		return "", false, true, false
	}
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return "", false, false, false
	}
	o := b.m[id]
	if o == nil {
		return "", false, true, false
	}
	if o.Origin != OriginAside {
		return "", false, true, true
	}
	if machine != "" && o.MachineID != "" && !s.sameMachine(machine, o.MachineID) {
		return "", false, true, true
	}
	return o.Ref, true, true, true
}

// isAside: conversation id is a side chat as far as the book tells (false while it cannot be read; the tool policy
// above treats that case on its own).
func (s *Service) isAside(ctx context.Context, id string) bool {
	_, aside, _, _ := s.asideParent(ctx, "", id)
	return aside
}

// asideAuthority uses only the manager's recorded source, never a parent supplied by the model. Unregistered sides
// and unreadable origins wait for recovery instead of acting as independent assistants (asidepolicy.Resolve).
func (s *Service) asideAuthority(ctx context.Context, machine, session, originHint string) (string, bool, error) {
	parent, aside, known, recorded := s.asideParent(ctx, machine, session)
	startParent, startKnown := s.startingAssistants.Aside(s.canonicalMachine(machine), recorded)
	check := firstNonEmpty(parent, startParent)
	var parentAside, parentReadable bool
	if check != "" {
		_, parentAside, parentReadable, _ = s.asideParent(ctx, machine, check)
	}
	return asidepolicy.New(session, parent, aside, known, recorded, parentAside, parentReadable, startParent, startKnown).
		Resolve(originHint == OriginAside || toolSetOf(ctx) == "aside", i18n.Err("assistant-aside.source_unverified"),
			func(p string) error { return s.conversationAvailable(ctx, machine, p) })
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
