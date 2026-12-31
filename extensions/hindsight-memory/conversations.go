package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type conversationHub interface {
	AssistantConversations(context.Context, wire.AssistantConversationsParams) (wire.AssistantConversationsResult, error)
	AssistantMessages(context.Context, wire.AssistantMessagesParams) (wire.AssistantMessagesResult, error)
}

type conversationRow struct {
	ID       string                  `json:"id"`
	Project  string                  `json:"project"`
	Messages []wire.AssistantMessage `json:"messages"`
}

type conversationInput struct {
	RecallMinScore *float64          `json:"recall_min_score,omitempty"`
	Endpoint       string            `json:"endpoint"`
	Bank           string            `json:"bank"`
	Root           string            `json:"root"`
	IDs            []string          `json:"ids"`
	Projects       []string          `json:"projects"`
	Forget         []string          `json:"forget"`
	Rows           []conversationRow `json:"rows"`
	Query          string            `json:"query"`
	Leader         string            `json:"leader,omitempty"`
	Worker         []string          `json:"worker"`
}

type conversations struct {
	input  conversationInput
	run    func(context.Context, conversationInput) ([]labeledEntry, error)
	seen   map[string]wire.AssistantConversation
	recent bool
	cancel context.CancelFunc
}

func startConversations(ctx context.Context, c config, endpoint, dir string, h conversationHub) *conversations {
	u, parseErr := url.Parse(endpoint)
	exe, exeErr := os.Executable()
	if !c.Enabled || !c.ConversationEnabled || !spacePattern.MatchString(c.ConversationBank) || parseErr != nil || !localEndpoint(u.Hostname()) || exeErr != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	bridge := &conversations{cancel: cancel, run: nodeRunner(filepath.Join(filepath.Dir(exe), "../assets/conversations/run.mjs")), input: conversationInput{
		RecallMinScore: c.RecallMinScore, Endpoint: endpoint, Bank: c.ConversationBank, Root: filepath.Join(dir, "conversations", c.ConversationBank),
		IDs: c.ConversationIDs, Projects: c.Projects, Forget: c.Forget,
	}}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for ctx.Err() == nil {
			if err := bridge.sync(ctx, h); err != nil && ctx.Err() == nil {
				println("Conversation sync failed; retrying in one minute")
			}
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
	}()
	return bridge
}

func nodeRunner(script string) func(context.Context, conversationInput) ([]labeledEntry, error) {
	return func(ctx context.Context, in conversationInput) ([]labeledEntry, error) {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		node := filepath.Join(filepath.Dir(script), "node")
		if _, err := os.Stat(node); os.IsNotExist(err) {
			node = "node"
		}
		cmd := exec.CommandContext(ctx, node, script)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		if os.Getenv("PERSONA_EXTENSION_SANDBOXED") == "1" {
			cmd.Env = append(cmd.Env, "HTTP_PROXY="+os.Getenv("HTTP_PROXY"), "HTTPS_PROXY="+os.Getenv("HTTPS_PROXY"), "NODE_USE_ENV_PROXY=1")
		}
		cmd.Stdin = bytes.NewReader(data)
		b, err := cmd.Output()
		if err != nil || in.Query == "" {
			return nil, err
		}
		var entries []labeledEntry
		err = json.Unmarshal(b, &entries)
		return entries, err
	}
}

func (c *conversations) inventory(ctx context.Context, h conversationHub, p wire.AssistantConversationsParams) (map[string]wire.AssistantConversation, error) {
	rows := map[string]wire.AssistantConversation{}
	for {
		page, err := h.AssistantConversations(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			selected := len(c.input.IDs) == 0 || slices.Contains(c.input.IDs, r.ID)
			permitted := r.Main && r.Project == "" || !r.Main && r.Project != "" && slices.Contains(c.input.Projects, r.Project)
			if selected && permitted && r.Origin == "user" && r.Space == "" && !slices.Contains(c.input.Forget, r.ID) {
				rows[r.ID] = r
			}
		}
		if page.NextOffset == nil {
			return rows, nil
		}
		if *page.NextOffset <= p.Offset {
			return nil, errors.New("invalid conversation cursor")
		}
		p.Offset = *page.NextOffset
	}
}

func (c *conversations) sync(ctx context.Context, h conversationHub) error {
	p := wire.AssistantConversationsParams{Since: "1970-01-01T00:00:00Z", IncludeArchived: !c.recent, Limit: 200}
	if c.recent {
		p.Since = time.Now().UTC().Add(-7*24*time.Hour + 5*time.Minute).Format(time.RFC3339)
	}
	current, err := c.inventory(ctx, h, p)
	if err != nil {
		return err
	}
	in := c.input
	in.Rows = []conversationRow{}
	complete := true
	for id, r := range current {
		if old, ok := c.seen[id]; ok && old.Project == r.Project && old.Updated.Equal(r.Updated) {
			continue
		}
		row := conversationRow{ID: id, Project: r.Project}
		p := wire.AssistantMessagesParams{ID: id}
		for {
			page, err := h.AssistantMessages(ctx, p)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				complete = false
				break
			}
			for _, m := range page.Messages {
				historical := m.Origin == "" && (m.SenderKind == "" || m.SenderKind == "human")
				user := m.Role == "user" && (historical || m.Origin == "human_direct")
				if user || m.Role == "assistant" && m.Origin == "" && m.SenderKind == "agent" {
					row.Messages = append(row.Messages, m)
				}
			}
			if page.NextSeq == nil {
				in.Rows = append(in.Rows, row)
				break
			}
			if p.AfterSeq != nil && *page.NextSeq <= *p.AfterSeq {
				return errors.New("invalid message cursor")
			}
			p.AfterSeq = page.NextSeq
		}
	}
	if len(in.Rows) > 0 {
		latest, err := c.inventory(ctx, h, p)
		if err != nil {
			return err
		}
		in.Rows = slices.DeleteFunc(in.Rows, func(row conversationRow) bool {
			next, ok := latest[row.ID]
			return !ok || next.Project != row.Project
		})
	}
	if _, err = c.run(ctx, in); err != nil {
		return err
	}
	c.recent = complete
	if c.seen == nil {
		c.seen = make(map[string]wire.AssistantConversation)
	}
	for _, row := range in.Rows {
		c.seen[row.ID] = current[row.ID]
	}
	return nil
}

func (c *conversations) lookup(ctx context.Context, p entriesEnvelope) <-chan []labeledEntry {
	if c == nil || p.ContractVersion != 2 || p.After != "" || p.Topic != "" || p.Query == "" {
		return nil
	}
	in := c.input
	in.Query = p.Query
	switch {
	case p.Scope == "worker" && p.Visibility == "shared" && (p.CallerScene == "dev_agent_handoff" || p.CallerScene == "work_space"):
		if p.AllSharedProjects && validSharedRequest(p) && len(in.Projects) > 0 {
			in.Worker = in.Projects
		} else if !p.AllSharedProjects && p.Project != "" && slices.Contains(in.Projects, p.Project) {
			in.Worker = []string{p.Project}
		} else {
			return nil
		}
	case p.Scope == "owner" && p.Visibility == "private" && p.CallerScene == "owner_main":
	case p.Scope == "owner" && p.Visibility == "private" && p.CallerScene == "owner_leader" && p.Project != "" && slices.Contains(in.Projects, p.Project):
		in.Leader = p.Project
	default:
		return nil
	}
	ch := make(chan []labeledEntry, 1)
	go func() {
		defer close(ch)
		if entries, err := c.run(ctx, in); err == nil {
			ch <- entries
		}
	}()
	return ch
}
