// Wave 12-2 guest session core: guest/room classification from node state,
// runtime rows and transcripts, plus the dispatch-time visitor and tool
// admission checks. Node state and root types stay behind W122GuestSessionDeps;
// root sentinel errors are passed in so errors.Is keeps matching the root vars.
package assistant

import (
	"cmp"
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// W122GuestSessionDeps is the node surface guest classification and admission use.
type W122GuestSessionDeps interface {
	// Classification inputs for W122GuestResolveSession.
	RevokedGuestKind(id string) (string, bool)
	GuestStateRow(id string) (cwd, kind string, tools []string, room, ok bool)
	GuestRoomID(id string) (kind, cwd string, ok bool)
	RuntimeCwd(id string) string
	RuntimeTranscript(id string) string
	GuestDirRoom(cwd string) bool
	GuestDirExt(cwd string) bool
	GuestTranscript(tid string) (guest, room bool)

	// Dispatch and tool admission.
	AwaitStateLoaded(ctx context.Context) error
	StatePresent() bool
	IsVisitorSession(id string) bool
	GuestVisitor(id string) (visitor, ok bool)
	GuestSessionInfo(id, cwd string) (isGuest, isRoom bool, kind string, tools []string, outCwd string)
	OwnerPath(cwd string) bool

	// State reads for guest identity and router attestation.
	W122GuestTools(id string) []string
	GuestRoomClaim(id string) (storedRoomID, provisionalRoomID string, hasGuestTools bool)
	IsRouterSession(id string) bool
	RouterState(id string) (profile, startOpID, routerPreassignedID string, ok bool)
}

// W122GuestKindOf returns the guest kind of id ("" for none or an extension guest).
func W122GuestKindOf(d W122GuestSessionDeps, id string) string {
	if id == "" {
		return ""
	}
	_, kind, _, room, ok := d.GuestStateRow(id)
	if !ok {
		return ""
	}
	if room {
		return execassistant.GuestMeeting
	}
	return kind
}

// W122GuestResolveSession wires node state, runtime and transcript callbacks into
// the node-free guest/room resolver.
func W122GuestResolveSession(d W122GuestSessionDeps, subagentSep, id, fallbackCwd string) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	origID := id
	if parent, _, ok := strings.Cut(id, subagentSep); ok {
		id = parent
	}
	return execassistant.ResolveGuestSessionInfo(
		id, origID, fallbackCwd,
		d.RevokedGuestKind,
		func(sid string) (string, string, []string, bool, bool) { return d.GuestStateRow(sid) },
		d.RuntimeCwd, d.GuestRoomID, d.RuntimeTranscript,
		d.GuestDirRoom, d.GuestDirExt, d.GuestTranscript)
}

// W122GuestCheckAgentVisitor applies the visitor/guest ownership checks on dispatch and
// at the runtime boundary.
func W122GuestCheckAgentVisitor(d W122GuestSessionDeps, ctx context.Context, resume, given, cwd string, marked bool,
	guestAgentErr, roomErr error) (bool, error) {
	if resume != "" || given != "" || marked {
		if err := d.AwaitStateLoaded(ctx); err != nil {
			return false, err
		}
	}
	if marked && (!d.StatePresent() || resume != "" && !d.IsVisitorSession(resume)) {
		return false, nodekit.ErrVisitorMismatch
	}
	if marked && resume == "" && given != "" {
		if visitor, ok := d.GuestVisitor(given); ok && (!visitor || nodekit.VisitorBinding(ctx) != "") {
			return false, nodekit.ErrVisitorMismatch
		}
	}
	for _, id := range []string{resume, given} {
		if guest, room, _, _, _ := d.GuestSessionInfo(id, cwd); guest {
			if room {
				return false, roomErr
			}
			return false, guestAgentErr
		}
		if given == "" {
			break
		}
	}
	return resume == "" && marked || d.IsVisitorSession(resume) || d.IsVisitorSession(given), nil
}

// W122GuestValidateRuntimePolicy validates the guest runtime policy and maps a room
// failure to the root room sentinel.
func W122GuestValidateRuntimePolicy(d W122GuestSessionDeps, isRoom bool, kind string, tools []string, cwd string, roomErr, guestAgentErr error) error {
	if !execassistant.ValidateGuestRuntimePolicy(isRoom, kind, tools, cwd, d.OwnerPath) {
		if isRoom {
			return roomErr
		}
		return guestAgentErr
	}
	return nil
}

// W122GuestCheckCwd refuses an empty, relative or owner-assistant working dir.
func W122GuestCheckCwd(d W122GuestSessionDeps, isRoom bool, cwd string, roomErr, guestAgentErr error) error {
	clean := strings.TrimSpace(cwd)
	if clean == "" || !filepath.IsAbs(clean) || d.OwnerPath(clean) {
		if isRoom {
			return roomErr
		}
		return guestAgentErr
	}
	return nil
}

// W122GuestTools returns id's guest tools (nil when not a guest).
func W122GuestTools(d W122GuestSessionDeps, subagentSep, id string) []string {
	if id == "" {
		return nil
	}
	id, _, _ = strings.Cut(id, subagentSep)
	return d.W122GuestTools(id)
}

// W122GuestMCPSessionID returns the manager-known room ID for a runtime guest.
func W122GuestMCPSessionID(d W122GuestSessionDeps, subagentSep, id string) string {
	if id == "" {
		return id
	}
	lookupID, _, _ := strings.Cut(id, subagentSep)
	stored, provisional, hasGuest := d.GuestRoomClaim(lookupID)
	if hasGuest {
		return cmp.Or(stored, provisional, id)
	}
	return id
}

// W122GuestToolAllowed reports whether toolName is permitted for a guest session.
func W122GuestToolAllowed(d W122GuestSessionDeps, id, toolName string) bool {
	isGuest, _, kind, tools, _ := d.GuestSessionInfo(id, "")
	return !isGuest || execassistant.CheckGuestToolsForKind(kind, tools) == nil &&
		slices.Contains(tools, compat.MCPToolIdentity(toolName))
}

// W122GuestRouterMCPAttestation projects the session profile and router flags.
func W122GuestRouterMCPAttestation(d W122GuestSessionDeps, subagentSep, id string) nodekit.RouterMCPAttestation {
	base, _, _ := strings.Cut(id, subagentSep)
	profile, startOpID, routerID, ok := d.RouterState(base)
	router := d.IsRouterSession(id)
	if !ok {
		profile = ""
	}
	return nodekit.NewSessionProfileAttestation(profile, router, startOpID, routerID)
}
