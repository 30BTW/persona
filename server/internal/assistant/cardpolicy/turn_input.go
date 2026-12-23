package cardpolicy

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ErrPermissionInputProvenance means a user item in the turn that raised a permission has neither trusted automated
// provenance nor evidence that the owner wrote it. Callers fail closed instead of guessing.
var ErrPermissionInputProvenance = errors.New("unattended permission input provenance unavailable")

// PermissionTurnItem classifies one user text or image item in the turn that raised a permission. owner reports the
// owner's own input, including a queued message and a protected paste; background reports trusted Persona automation.
// Queued alone never decides: an owner message queued into a background round stays owner input.
func PermissionTurnItem(it proto.Item) (owner, background bool, err error) {
	if source := prompts.ItemSource(it); source != nil {
		// A directly answered card can continue an interactive turn. Scheduled
		// sources can also be subscribed without a person starting this turn.
		if source.Kind == proto.SourceNotice && source.OwnerSubscribed {
			return true, false, nil
		}
		switch source.Kind {
		case proto.SourcePatrol, proto.SourceFollowup, proto.SourceConversation, proto.SourceSupervision, proto.SourceExtension, proto.SourceNotice:
			return false, true, nil
		}
	}
	// Inbox follow-up notices predate MessageSource. Keep their exact injected template, while protected owner
	// messages stay owner input.
	if it.ClientMsgID == "" && !prompts.UserAuthoredContext(it.Text) {
		if in := prompts.ParseInjected(it.Text); in != nil && in.Kind == proto.InjectedSystem && in.State == "inbox" {
			return false, true, nil
		}
	}
	if (it.ClientMsgID != "" && !IsHubDispatchedClientMsgID(it.ClientMsgID)) || prompts.UserAuthoredContext(it.Text) {
		return true, false, nil
	}
	return false, false, ErrPermissionInputProvenance
}

// OwnerStartedTurn reports whether the owner started or joined the turn of items, for a question that does not say whose
// decision it is. It is stricter than PermissionTurnItem, which also decides who answers permissions: every message that
// names a source is somebody else's, except the notice that carries the owner's answer to a card, and so is the
// automatic CI wake, which names none. A turn resumed after a restart belongs to whoever started it, which resumed
// tells by the continuation's id. An item of unknown origin fails the whole turn, as it does there.
func OwnerStartedTurn(items []proto.Item, resumed func(clientMsgID string) bool) bool {
	for _, it := range items {
		if !turnInput(it) {
			continue
		}
		source := prompts.ItemSource(it)
		switch {
		case source != nil:
			if source.Kind == proto.SourceNotice && source.OwnerSubscribed {
				return true
			}
		case transcript.IsAutoResumeContinuationID(it.ClientMsgID):
			if resumed(it.ClientMsgID) {
				return true
			}
		case strings.HasPrefix(it.ClientMsgID, "ci-"): // agents_work_ci.go
		default:
			if owner, _, err := PermissionTurnItem(it); owner || err != nil {
				return owner
			}
		}
	}
	return false
}

// turnInput reports whether it is a message that can start or join a turn, not a tool's result.
func turnInput(it proto.Item) bool {
	return it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage)
}

// ScanPermissionTurnItems applies the permission-turn item filter and classifies every
// qualifying user item in order. The first owner-authored item decides the turn
// (owner=true); otherwise automated reports whether any trusted automated input was
// seen. A provenance failure on a qualifying item is returned as err so the caller
// fails closed instead of guessing who started the turn.
func ScanPermissionTurnItems(items []proto.Item) (owner, automated bool, err error) {
	for _, it := range items {
		if !turnInput(it) {
			continue
		}
		isOwner, isAutomated, perr := PermissionTurnItem(it)
		if perr != nil {
			return false, false, perr
		}
		if isOwner {
			return true, false, nil
		}
		automated = automated || isAutomated
	}
	return false, automated, nil
}
