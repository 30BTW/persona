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

// Space conversations query other resources on demand, keeping the main snapshot out of each turn.
const (
	spaceContextMax    = 600
	spaceOwnerMax      = 40
	spaceLookupTimeout = 2 * time.Second
)

// contextSpace prefers the recorded space, then the session and its directory. For older nodes
// without a directory, ambiguous in-flight starts suppress the main snapshot. Unknown sessions
// also omit the main-only notification list.
func (s *Service) contextSpace(ctx context.Context, p ContextParams, background bool) (track string, suppressMain, known bool) {
	id := p.SessionID
	sup, _ := s.activeSupervisor(ctx, id)
	if background || s.isMain(ctx, id) || sup.IsDirection() {
		return "", false, true
	}
	if id != "" {
		if space, ok := s.notedSpaces(ctx, []string{id})[id]; ok {
			return space, false, true
		}
		if sup.IsSpace() {
			return sup.Space, false, true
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

// Unknown tracks still get an isolated context named by slug.
func (s *Service) spaceContext(ctx context.Context, slug, sessionID string) string {
	title := slug
	health := false
	if e, ok := s.trackEntryOf(ctx, slug); ok {
		if e.Config.Context == "none" {
			return ""
		}
		title, health = cmp.Or(e.Title, slug), e.Title == "" && slug == SpaceHealth
	}
	hello := s.hello(ctx)
	c := prompts.SpaceContext{Now: time.Now().In(s.location(ctx)), Health: health, Language: answerLanguage(hello.Locale),
		Title: textfmt.Cut(oneLine(title), trackTitleMax), Owner: textfmt.Cut(oneLine(hello.Owner), spaceOwnerMax)}
	c.Zone = c.Now.Location().String()
	var name string
	c.Role, c.SpaceSupervisorID, name = s.supervisors(ctx).SpaceContextRole(ctx, slug, sessionID)
	if c.SpaceSupervisorID != "" {
		titles, _ := s.conversationTitles()
		c.SpaceSupervisorTitle = textfmt.Cut(cmp.Or(oneLine(titles[c.SpaceSupervisorID].title), oneLine(name)), spaceOwnerMax)
	}
	return textfmt.Cut(prompts.RenderSpaceContext(c), spaceContextMax)
}
