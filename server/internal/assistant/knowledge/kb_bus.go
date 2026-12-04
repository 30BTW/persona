package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// What the hub asks of the knowledge base and tells it (assistantwire.MethodKB*, EventKB*; BusHub passes them here):
// the hub's own features that read it (the inbox's AI twin, the agents' triage), deleting a source's data, the posts
// of the connectors' programs; a source with something new, an agent's finished turn.

// Request answers one of the hub's kb.* calls; false for any other method.
func (c *Component) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if out, ok, err := c.RPCRequest(ctx, method, params); ok {
		return out, true, err
	}
	decode := func(v any) error {
		if err := json.Unmarshal(params, v); err != nil {
			return &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": " + err.Error()}
		}
		return nil
	}
	switch method {
	case assistantwire.MethodKBOwner:
		return answerRequest(ctx, assistantwire.KBOwnerMethod, func(out any) error {
			return DecodeParams(method, params, out)
		}, func(ctx context.Context, _ buswire.None) (assistantwire.KBOwner, error) {
			out, err := c.kbOwner(ctx)
			return out, kbError(err)
		})
	case assistantwire.MethodKBContext:
		return answerRequest(ctx, assistantwire.KBContextMethod, decode, func(ctx context.Context, p assistantwire.KBContextParams) (assistantwire.KBContextResult, error) {
			return assistantwire.KBContextResult{Context: c.ChatContext(ctx, string(p.ChatID))}, nil
		})
	case assistantwire.MethodKBProjects:
		return answerRequest(ctx, assistantwire.KBProjectsMethod, decode, func(ctx context.Context, p assistantwire.KBProjectsParams) (assistantwire.KBProjectsResult, error) {
			out := assistantwire.KBProjectsResult{Projects: []assistantwire.KBProject{}}
			if e, _ := c.Get(ctx); e != nil {
				for _, pr := range e.ProjectsForDir(string(p.MachineID), p.Cwd) {
					out.Projects = append(out.Projects, assistantwire.KBProject{Slug: pr.Slug, Name: pr.Name})
				}
			}
			return out, nil
		})
	case assistantwire.MethodKBForget:
		return answerRequest(ctx, assistantwire.KBForgetMethod, decode, func(ctx context.Context, p assistantwire.KBForget) (assistantwire.KBForgotten, error) {
			out, err := c.Forget(ctx, p.Source, p.ArchiveSources...)
			return out, kbError(err)
		})
	case assistantwire.MethodKBPostsPut:
		return answerRequest(ctx, assistantwire.KBPostsPutMethod, decode, func(ctx context.Context, p assistantwire.KBPosts) (assistantwire.KBPostsPutResult, error) {
			statuses, err := c.PutPosts(ctx, p)
			return assistantwire.KBPostsPutResult{Statuses: statuses}, err
		})
	case assistantwire.MethodKBPostsComments:
		return answerRequest(ctx, assistantwire.KBPostsCommentsMethod, decode, func(ctx context.Context, p assistantwire.KBPosts) (assistantwire.KBPostsCommentsAck, error) {
			return assistantwire.KBPostsCommentsAck{}, c.kbPutComments(ctx, p)
		})
	case assistantwire.MethodKBPostsPending:
		return answerRequest(ctx, assistantwire.KBPostsPendingMethod, decode, func(ctx context.Context, p assistantwire.KBPosts) (assistantwire.KBPostsPendingResult, error) {
			posts, err := c.kbPendingPosts(ctx, p)
			return assistantwire.KBPostsPendingResult{Posts: posts}, err
		})
	case assistantwire.MethodKBArchivedChats:
		return answerRequest(ctx, assistantwire.KBArchivedChatsMethod, decode, func(ctx context.Context, p assistantwire.KBPosts) (assistantwire.KBArchivedChatsResult, error) {
			chats, err := c.kbArchivedChats(ctx, p)
			return assistantwire.KBArchivedChatsResult{Chats: chats}, err
		})
	}
	return nil, false, nil
}

// Event takes one of the hub's kb.* events; false for any other.
func (c *Component) Event(ctx context.Context, name string, params json.RawMessage) (bool, error) {
	switch name {
	case assistantwire.EventKBKick:
		var k assistantwire.KBKick
		if len(params) > 0 {
			_ = json.Unmarshal(params, &k) // a manager before #1562 sends {}: only the round
		}
		c.kbNoteKick(k)
		c.kbKick()
	case assistantwire.EventKBAgentTurn:
		var t assistantwire.KBAgentTurn
		if err := json.Unmarshal(params, &t); err != nil {
			return true, err
		}
		c.AgentTurn(ctx, t)
	default:
		return false, nil
	}
	return true, nil
}

// ChatContext is what the knowledge base knows about a chat and its first three projects (shared/kb_blocks.md):
// the inbox's AI twin starts with it, a plugin's /agent reads it (GET /api/v1/kb/chats/{id}/context). nil without
// such a chat.
func (s *Component) ChatContext(ctx context.Context, id string) *prompts.KBContext {
	e, _ := s.Get(ctx)
	if e == nil || id == "" {
		return nil
	}
	c, ok := e.Store.Chat(id)
	if !ok {
		return nil
	}
	return kbContext(e, c)
}

func kbContext(e *kb.Engine, c *kb.Chat) *prompts.KBContext {
	out := &prompts.KBContext{ChatID: c.ID, ChatName: c.Name}
	if sum := e.Store.Summary(kb.KindChat, c.ID); sum != "" {
		out.Summary = textfmt.Clip(sum, 4000)
	}
	for i, slug := range c.Projects {
		if i >= 3 {
			break
		}
		if p, ok := e.Store.Project(slug); ok {
			out.Projects = append(out.Projects, prompts.KBProject{Name: p.Name, Summary: textfmt.Clip(e.Store.Summary(kb.KindProject, slug), 3000)})
		}
	}
	return out
}

// Forget removes a connector's archived content, index rows, project associations and cursors (DELETE /api/v1/connectors/{id}/data and …/archive, DELETE /api/v1/imessage/data).
func (c *Component) Forget(ctx context.Context, source string, archiveSources ...string) (assistantwire.KBForgotten, error) {
	c.kb.sourceWrites.Lock()
	defer c.kb.sourceWrites.Unlock()
	c.kb.postWrites.Lock()
	defer c.kb.postWrites.Unlock()
	if c.ReadOnly(ctx) {
		return assistantwire.KBForgotten{}, kb.ErrReadOnly
	}
	e, err := c.Get(ctx)
	if errors.Is(err, ErrKBOff) {
		return assistantwire.KBForgotten{}, nil
	} else if err != nil {
		return assistantwire.KBForgotten{}, err
	}
	var unindex func(string, []string) error
	if idx, ok := c.host.Store().(kbIndex); ok {
		unindex = func(kind string, ids []string) error {
			return idx.DeleteKBEntities(ctx, kind, ids)
		}
	}
	f, err := e.ForgetSourceWithIndex(source, archiveSources, unindex)
	if err != nil {
		return assistantwire.KBForgotten{}, err
	}
	for _, name := range append([]string{source}, archiveSources...) {
		if err := c.kbForgetOwner(name); err != nil {
			return assistantwire.KBForgotten{}, err
		}
	}
	c.kbForgotten(source)
	items := 0
	for _, ids := range f.Items {
		items += len(ids)
	}
	return assistantwire.KBForgotten{Chats: len(f.Chats), People: len(f.People), Posts: len(f.Posts), Items: items}, nil
}

// AgentTurn files an agent's finished turn under the projects whose code directories it works in: one timeline
// line with what it came to, at most one per agent and 30 minutes (a busy agent finishes many short turns). One that
// comes before the knowledge base opened waits for it (the latest of each agent).
func (c *Component) AgentTurn(ctx context.Context, t assistantwire.KBAgentTurn) {
	if !c.Writable(ctx) || strings.TrimSpace(t.Line) == "" {
		return
	}
	e, err := c.Get(ctx)
	if errors.Is(err, ErrKBNotOpen) {
		c.kb.mu.Lock()
		c.kb.waiting = queueTurn(c.kb.waiting, t, kbWaitingMost)
		c.kb.mu.Unlock()
		c.Wake() // the loop tries again in a second, not at its next round
		return
	}
	if e == nil {
		return
	}
	c.kbFileTurn(e, t)
}

// TakeWaiting files the turns that came before the knowledge base opened.
func (c *Component) TakeWaiting(e *kb.Engine) {
	c.kb.mu.Lock()
	list := c.kb.waiting
	c.kb.waiting = nil
	c.kb.mu.Unlock()
	if e.Store.ReadOnly() {
		return
	}
	for _, t := range list {
		c.kbFileTurn(e, t)
	}
}

// queueTurn adds t to list, the latest of each agent, at most most (the oldest go).
func queueTurn(list []assistantwire.KBAgentTurn, t assistantwire.KBAgentTurn, most int) []assistantwire.KBAgentTurn {
	list = slices.DeleteFunc(list, func(o assistantwire.KBAgentTurn) bool {
		return o.MachineID == t.MachineID && o.SessionID == t.SessionID
	})
	if len(list) >= most {
		list = list[len(list)-most+1:]
	}
	return append(list, t)
}

func (c *Component) kbFileTurn(e *kb.Engine, t assistantwire.KBAgentTurn) {
	if e.Store.ReadOnly() {
		return
	}
	projects := e.ProjectsForAgent(t.MachineID, t.SessionID, t.Cwd)
	if len(projects) == 0 {
		return
	}
	key := t.MachineID + "/" + t.SessionID
	c.kb.mu.Lock()
	if c.kb.agentAt == nil {
		c.kb.agentAt = map[string]time.Time{}
	}
	if time.Since(c.kb.agentAt[key]) < 30*time.Minute {
		c.kb.mu.Unlock()
		return
	}
	c.kb.agentAt[key] = time.Now()
	c.kb.mu.Unlock()
	title := t.Title
	if title == "" || title == "Claude Code" {
		title = filepath.Base(t.Cwd)
	}
	line := textfmt.Clip(strings.Join(strings.Fields(t.Line), " "), 160)
	for _, p := range projects {
		if _, err := e.Apply(kb.KindProject, p.Slug, kb.Update{Log: line, Source: "Agent · " + title + " · " + t.MachineID}); err != nil {
			c.host.Logf("kb: agent log %s: %v", p.Slug, err)
		}
	}
}
