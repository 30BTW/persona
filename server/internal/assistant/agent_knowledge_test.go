//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDispatchedAgentKnowledge(t *testing.T) {
	ctx := context.Background()
	archive := t.TempDir()
	hub := newFakeHub()
	hub.hello.KB = &assistantwire.KBSettings{}
	hub.hello.Assistant.WorkMachines = []string{"work"}
	store := &memStore{}
	s := withSettings(t, hub, New(Options{
		Hub: hub, Devices: newFleetDevs(), Store: func() Store { return store },
		Logf: testLogf(t), KB: &knowledge.Options{Dir: archive},
	}))
	t.Cleanup(s.knowledge.End)

	task, err := s.createTodo(ctx, "Cross-project lookup", "", "assistant-session", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, machine := range []string{"mac", "work"} {
		if err := s.linkTodoAgent(ctx, task.ID, machine, "worker", task.Title, "/code/app", "codex"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.guestSet(ctx, "mac", "worker-guest", []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead}); err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, task.ID, "mac", "worker-guest", task.Title, "/code/app", "codex"); err != nil {
		t.Fatal(err)
	}

	nodeRequest := func(t *testing.T, machine, method string, input map[string]any) any {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		out, handled, err := s.NodeRequest(ctx, machine, method, raw)
		if err != nil || !handled {
			t.Fatalf("%s: handled=%v, error=%v", method, handled, err)
		}
		return out
	}
	tools := func(t *testing.T, machine, session string) []proto.Tool {
		t.Helper()
		out := nodeRequest(t, machine, "mcp.tools", map[string]any{"session_id": session}).(map[string]any)
		list, ok := out["tools"].([]proto.Tool)
		if !ok {
			t.Fatalf("tool discovery: %v", out)
		}
		return list
	}
	call := func(t *testing.T, machine, session, name string, args map[string]string) proto.ToolResult {
		t.Helper()
		return nodeRequest(t, machine, "mcp.call", map[string]any{"session_id": session, "name": name, "args": args}).(proto.ToolResult)
	}
	assertResult := func(t *testing.T, got proto.ToolResult, want string) {
		t.Helper()
		if got.IsError || resultText(got) != want {
			t.Fatalf("got %v, want %q", got, want)
		}
	}
	write := func(t *testing.T, path, contents string) string {
		t.Helper()
		path = filepath.Join(archive, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	const query = "synthesis"
	const project = "projects/other-project/agent-notes.md"
	const topic = "topics/release-practices/agent-notes.md"
	const emptySearch = `{"paths":[],"truncated":false}`
	find := func(t *testing.T, args map[string]string) proto.ToolResult {
		return call(t, "mac", "worker", assistantwire.KBAgentSearch, args)
	}
	read := func(t *testing.T, path string) proto.ToolResult {
		return call(t, "mac", "worker", assistantwire.KBAgentRead, map[string]string{"path": path})
	}

	for _, name := range []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead, "kb_search", "kb_get", "kb_list", "kb_update"} {
		listed := slices.ContainsFunc(tools(t, "mac", "worker"), func(tool proto.Tool) bool { return tool.Name == name })
		if listed != slices.Contains(agentKnowledgeToolNames, name) {
			t.Errorf("unexpected discovery result for %s: %v", name, listed)
		}
	}

	t.Run("private by default", func(t *testing.T) {
		const private = "synthesis private source"
		for _, path := range []string{
			"projects/other-project/summary.md", "projects/other-project/log.md",
			"projects/other-project/meta.json", "projects/other-project/memory.jsonl",
			"topics/release-practices/summary.md", "topics/release-practices/points.json",
			"projects/unshared/agent-notes.md.bak", "projects/.trash/agent-notes.md",
			"chats/source/agent-notes.md", "mail/source/agent-notes.md", "recordings/source/agent-notes.md",
			"people/source/agent-notes.md", "docs/source/agent-notes.md", "other/source/agent-notes.md",
		} {
			write(t, path, private)
			if !read(t, path).IsError {
				t.Errorf("read exposed %s", path)
			}
		}
		assertResult(t, find(t, map[string]string{"query": query}), emptySearch)
		for _, scope := range []string{"chats", "mail", "recordings", "people", "docs", "other"} {
			if !find(t, map[string]string{"query": query, "scope": scope}).IsError {
				t.Errorf("search accepted disallowed scope %s", scope)
			}
		}
		for _, name := range []string{"kb_search", "kb_get", "kb_list", "kb_update"} {
			if !call(t, "mac", "worker", name, map[string]string{"kind": "chats", "id": "source", "query": query}).IsError {
				t.Errorf("called unrestricted tool %s", name)
			}
		}
	})

	t.Run("publish, search, read and revoke", func(t *testing.T) {
		projectNote := write(t, project, "# Project synthesis\n- Timeline: shipped a bounded rollout.")
		write(t, topic, "# Topic synthesis\n- Use a dry run before a rollout.")
		assertResult(t, find(t, map[string]string{"query": "SYNTHESIS"}), `{"paths":["`+project+`","`+topic+`"],"truncated":false}`)
		assertResult(t, find(t, map[string]string{"query": query, "scope": "topics"}), `{"paths":["`+topic+`"],"truncated":false}`)
		assertResult(t, read(t, project), "# Project synthesis\n- Timeline: shipped a bounded rollout.")
		assertResult(t, read(t, topic), "# Topic synthesis\n- Use a dry run before a rollout.")
		for _, path := range []string{
			"projects/../chats/source/agent-notes.md", "projects/other-project/../other-project/agent-notes.md",
			"projects//other-project/agent-notes.md", `projects\other-project\agent-notes.md`,
			"/" + project, "projects/%2e%2e/agent-notes.md",
		} {
			if !read(t, path).IsError {
				t.Errorf("read accepted non-canonical path %q", path)
			}
		}

		for _, caller := range [][2]string{{"mac", ""}, {"mac", "unlinked"}, {"mac", "worker-guest"}} {
			machine, session := caller[0], caller[1]
			for _, tool := range tools(t, machine, session) {
				if slices.Contains(agentKnowledgeToolNames, tool.Name) {
					t.Errorf("%v discovered %s", caller, tool.Name)
				}
			}
			if !call(t, machine, session, assistantwire.KBAgentRead, map[string]string{"path": project}).IsError ||
				!call(t, machine, session, assistantwire.KBAgentSearch, map[string]string{"query": query}).IsError {
				t.Errorf("%v used a private knowledge tool", caller)
			}
		}
		// A computer carrying legacy work metadata gets the same agent knowledge tools as a personal computer.
		for _, name := range agentKnowledgeToolNames {
			if !slices.ContainsFunc(tools(t, "work", "worker"), func(tool proto.Tool) bool { return tool.Name == name }) {
				t.Errorf("legacy work computer did not discover %s", name)
			}
		}
		assertResult(t, call(t, "work", "worker", assistantwire.KBAgentRead, map[string]string{"path": project}), "# Project synthesis\n- Timeline: shipped a bounded rollout.")
		assertResult(t, call(t, "work", "worker", assistantwire.KBAgentSearch, map[string]string{"query": query, "scope": "topics"}), `{"paths":["`+topic+`"],"truncated":false}`)

		if err := os.Remove(projectNote); err != nil {
			t.Fatal(err)
		}
		if !read(t, project).IsError {
			t.Error("removed note remained readable")
		}
		assertResult(t, find(t, map[string]string{"query": query, "scope": "projects"}), emptySearch)
	})

	t.Run("links do not publish source content", func(t *testing.T) {
		source := filepath.Join(archive, "recordings", "source", "agent-notes.md")
		noteDir := filepath.Join(archive, "projects", "linked-file")
		if err := os.Mkdir(noteDir, 0700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(noteDir, "agent-notes.md")
		if err := os.Link(source, link); err != nil {
			t.Fatal(err)
		}
		if !read(t, "projects/linked-file/agent-notes.md").IsError {
			t.Error("read followed a hard link to a recording")
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(source, link); err == nil {
			if !read(t, "projects/linked-file/agent-notes.md").IsError {
				t.Error("read followed a symlink to a recording")
			}
		} else if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		entry := filepath.Join(archive, "projects", "linked-directory")
		if err := os.Symlink(filepath.Dir(source), entry); err == nil {
			if !read(t, "projects/linked-directory/agent-notes.md").IsError {
				t.Error("read followed a linked directory to a recording")
			}
		} else if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		assertResult(t, find(t, map[string]string{"query": query, "scope": "projects"}), emptySearch)
	})

	t.Run("note has a size bound", func(t *testing.T) {
		write(t, project, strings.Repeat(query, 16*1024))
		if !read(t, project).IsError {
			t.Error("oversized note was read")
		}
		assertResult(t, find(t, map[string]string{"query": query, "scope": "projects"}), emptySearch)
	})
}
