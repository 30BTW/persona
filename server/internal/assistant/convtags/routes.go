package convtags

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host is what the routes need from the assistant's root package: where a conversation runs, its tags in the book, the
// group list, and the writes that change them.
type Host interface {
	// ConversationMachine is the machine conversation id is on; false when id is not a conversation id at all.
	ConversationMachine(ctx context.Context, id string) (string, bool)
	// ConversationTags is the conversation's tags in the book; false while the book cannot be read.
	ConversationTags(ctx context.Context, id string) ([]string, bool)
	// SetConversationTags replaces the conversation's tags as the user's change and reports whether anything changed.
	SetConversationTags(ctx context.Context, machine, id string, tags []string) (bool, error)
	// RenameConversationTag replaces tag from with to on every conversation carrying it, archived ones too.
	RenameConversationTag(ctx context.Context, from, to string) error
	// Groups is the group list in effect (Groups).
	Groups(ctx context.Context) []assistantwire.ConversationGroup
	// UpdateGroups changes the saved group list and the filter entries under the settings lock: fn gets the list in
	// effect and the entries and returns both; an error from fn leaves the settings as they were.
	UpdateGroups(ctx context.Context, fn func([]assistantwire.ConversationGroup, []string) ([]assistantwire.ConversationGroup, []string, error)) error
}

// bodyMax bounds the routes' JSON bodies.
const bodyMax = 1 << 16

var errConversationID = errors.New("invalid conversation id")

// Routes registers the routes that change a conversation's tags and its group.
func Routes(handle func(string, http.HandlerFunc), h Host) {
	// PUT .../tags replaces one conversation's tags.
	handle("PUT /api/v1/assistant/conversations/{id}/tags", func(w http.ResponseWriter, r *http.Request) {
		machine, id, ok := conversation(w, r, h, i18n.Err("assistant-model_pick.err_role"))
		if !ok {
			return
		}
		var in struct {
			Tags []string `json:"tags"`
		}
		if err := reqbody.Decode(w, r, &in, bodyMax); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		changed, err := h.SetConversationTags(r.Context(), machine, id, in.Tags)
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "changed": changed})
	})
	handle(assistantwire.RouteConversationGroup, func(w http.ResponseWriter, r *http.Request) {
		machine, id, ok := conversation(w, r, h, i18n.Err("http-status.forbidden"))
		if !ok {
			return
		}
		var in assistantwire.ConversationGroupMove
		if err := reqbody.Decode(w, r, &in, bodyMax); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		changed, err := moveToGroup(r.Context(), h, machine, id, strings.TrimSpace(in.Group), in.Color)
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.ConversationGroupAnswer{OK: true, Changed: changed})
	})
	handle(assistantwire.RouteConversationGroupRename, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		var in assistantwire.ConversationGroupRename
		if err := reqbody.Decode(w, r, &in, bodyMax); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		changed, err := renameGroup(r.Context(), h, strings.TrimSpace(in.From), strings.TrimSpace(in.To))
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.ConversationGroupAnswer{OK: true, Changed: changed})
	})
}

// conversation reads the route's conversation: refused (with refusal) unless the device may change things, and refused
// as a bad request unless the path names a conversation id.
func conversation(w http.ResponseWriter, r *http.Request, h Host, refusal error) (machine, id string, ok bool) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, refusal)
		return "", "", false
	}
	id = r.PathValue("id")
	if machine, ok = h.ConversationMachine(r.Context(), id); !ok {
		apierr.Write(w, http.StatusBadRequest, errConversationID)
	}
	return machine, id, ok
}

// moveToGroup moves the conversation into group ("" takes it out of its group). A group that does not exist yet is
// added at the end of the list with color, once the chat's tags took it: a chat that cannot be tagged leaves no group.
func moveToGroup(ctx context.Context, h Host, machine, id, group, color string) (bool, error) {
	tags, read := h.ConversationTags(ctx, id)
	if !read {
		return false, errBookUnread
	}
	groups := h.Groups(ctx)
	next, err := Moved(tags, groups, group)
	if err != nil {
		return false, err
	}
	created := group != "" && indexOf(groups, group) < 0
	if created {
		if _, err := NormalizeGroups(append(slices.Clone(groups), assistantwire.ConversationGroup{Tag: group, Color: color})); err != nil {
			return false, err
		}
	}
	changed, err := h.SetConversationTags(ctx, machine, id, next)
	if err != nil || !created {
		return changed, err
	}
	return true, h.UpdateGroups(ctx, func(groups []assistantwire.ConversationGroup, filters []string) ([]assistantwire.ConversationGroup, []string, error) {
		if indexOf(groups, group) >= 0 { // made meanwhile, by another device
			return groups, filters, nil
		}
		out, err := NormalizeGroups(append(slices.Clone(groups), assistantwire.ConversationGroup{Tag: group, Color: color}))
		return out, filters, err
	})
}

// renameGroup renames group from to to on every chat carrying it, in the group list and in the filter entries. The
// chats go first: a failed list write is retried with the same request, which then finds the chats already renamed.
func renameGroup(ctx context.Context, h Host, from, to string) (bool, error) {
	if _, err := NormalizeGroups([]assistantwire.ConversationGroup{{Tag: to}}); err != nil {
		return false, err
	}
	if err := renameAllowed(h.Groups(ctx), from, to); err != nil || from == to {
		return false, err
	}
	if err := h.RenameConversationTag(ctx, from, to); err != nil {
		return false, err
	}
	return true, h.UpdateGroups(ctx, func(groups []assistantwire.ConversationGroup, filters []string) ([]assistantwire.ConversationGroup, []string, error) {
		if err := renameAllowed(groups, from, to); err != nil {
			return nil, nil, err
		}
		out := slices.Clone(groups)
		out[indexOf(out, from)].Tag = to
		if renamed, ok := Renamed(filters, from, to); ok {
			filters = renamed
		}
		return out, filters, nil
	})
}

func renameAllowed(groups []assistantwire.ConversationGroup, from, to string) error {
	if indexOf(groups, from) < 0 {
		return errNoGroup
	}
	if from != to && indexOf(groups, to) >= 0 {
		return errGroupExists
	}
	return nil
}

var errBookUnread = errors.New("conversation tags could not be read")

// writeError answers a refused write: a broken rule is the request's fault, a missing group 404, a taken name 409, the
// rest the hub's.
func writeError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrTagTooLong), errors.Is(err, ErrTagTooMany), errors.Is(err, errGroupsTooMany),
		errors.Is(err, errGroupColor), errors.Is(err, errGroupName):
		code = http.StatusBadRequest
	case errors.Is(err, errNoGroup):
		code = http.StatusNotFound
	case errors.Is(err, errGroupExists):
		code = http.StatusConflict
	case errors.Is(err, errBookUnread):
		code = http.StatusServiceUnavailable
	}
	apierr.Write(w, code, err)
}
