package assistant

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A conversation in a space gets a short context of its own with each message instead of the main chat's full snapshot:
// the time, the space, and the owner's language. Space conversations have the same tool capabilities as main and query
// Agents, computers, tasks, and other conversations on demand, with their default list scope set to their own space.

// spaceContextMax bounds a track conversation's context, in characters.
const spaceContextMax = 600

// spaceOwnerMax bounds the owner's name in it, in characters (a track's title is bounded by trackTitleMax).
const spaceOwnerMax = 40

// spaceLookupTimeout bounds asking the conversation's computer for its space when the manager never noted it.
const spaceLookupTimeout = 2 * time.Second

// contextTrack is the track conversation p.SessionID works in when that is one other than the main space, else "".
// The main conversation, a leader and the background supervisor are the main space's and are not looked up, so their
// context is what it was. Another is told as the manager noted it (notedSpaces), else as its computer lists it, a
// directory inside a track counting as the track (runSpace: telling a track's conversation for the main space's would
// show it the snapshot). Before the first turn's session is noted or listed (including an empty-id Codex start), the
// node's reported directory p.Cwd resolves the space; for older nodes without Cwd, in-flight starts on the machine
// resolve an unambiguous space, and suppressMain is true when concurrent starts span different spaces so a space
// conversation never receives the main snapshot (#17557).
func (s *Service) contextTrack(ctx context.Context, p ContextParams, background bool) (track string, suppressMain bool) {
	track, suppressMain, _ = s.contextSpace(ctx, p, background)
	return track, suppressMain
}

// contextSpace is contextTrack and whether the space was told: the conversation is the main one, a leader or the
// supervisor, or its space came from a record (noted, listed, the node's directory, an unambiguous start). known is
// false when nothing says: the conversation then gets the main snapshot as before, minus what only the main space
// may see (the recently notified list, notified_snapshot.go).
func (s *Service) contextSpace(ctx context.Context, p ContextParams, background bool) (track string, suppressMain, known bool) {
	id := p.SessionID
	if background || (id != "" && (s.isMain(ctx, id) || s.isLeader(ctx, id))) {
		return "", false, true
	}
	if id != "" {
		if space, ok := s.notedSpaces(ctx, []string{id})[id]; ok {
			return space, false, true
		}
	}
	machine := cmp.Or(p.MachineID, s.settings(ctx).MachineID)
	if id != "" && machine != "" {
		lctx, cancel := context.WithTimeout(ctx, spaceLookupTimeout)
		defer cancel()
		if c, ok := s.session(lctx, machine, id); ok {
			return runSpace(c), false, true
		}
	}
	if cwd := strings.TrimSpace(p.Cwd); cwd != "" {
		return runSpace(proto.Session{Cwd: cwd}), false, true
	}
	if machine != "" {
		if space, known, ambiguous := s.startingSpace(machine, id); known {
			return space, false, true
		} else if ambiguous {
			return "", true, false
		}
	}
	return "", false, false
}

// spaceContext is the context of a conversation in track slug (prompts/assistant/space_context.md), at most
// spaceContextMax characters; "" for a track whose kind asks for none (context "none"). A track the registry does not
// know still gets this short context named by its slug rather than the main chat's snapshot.
func (s *Service) spaceContext(ctx context.Context, slug string) string {
	title := slug
	health := false
	if e, ok := s.trackEntryOf(ctx, slug); ok {
		if e.Config.Context == "none" {
			return ""
		}
		title, health = e.Title, e.Title == "" && slug == SpaceHealth
		if title == "" {
			title = slug
		}
	}
	hello := s.hello(ctx)
	c := prompts.SpaceContext{Now: time.Now().In(s.location(ctx)), Health: health, Language: answerLanguage(hello.Locale),
		Title: textfmt.Cut(oneLine(title), trackTitleMax), Owner: textfmt.Cut(oneLine(hello.Owner), spaceOwnerMax)}
	c.Zone = c.Now.Location().String()
	return textfmt.Cut(prompts.RenderSpaceContext(c), spaceContextMax)
}
