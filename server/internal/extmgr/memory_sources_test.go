package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMemorySourcePurgeKeepsUnexposedLegacyRecall(t *testing.T) {
	h, _ := extensionTestHub(t)
	installForTest(t, h, memorySourcePackage(t))
	ctx := t.Context()
	bounds := MemoryReadBounds{PageLimit: 200, ReadTimeout: time.Second * 10, TotalMost: 1 << 20, CallTimeout: time.Second * 3, AnswerMost: 1 << 20}
	waitLong(t, "memory source read", func() bool {
		reads := h.MemorySourceReads(ctx, bounds)
		return len(reads) == 1 && reads[0].Err == nil && len(reads[0].Pages) > 0
	})
	st := memorypurge.StoreOf(h.store)
	if st == nil {
		t.Fatal("durable ledger unavailable")
	}
	gen := h.MemorySourcesGeneration()
	i, err := memorypurge.Accept(ctx, st, "forget", assistantwire.PurgeSelector{Source: "connector"}, nil)
	if err != nil || len(i.Receipts) != 0 {
		t.Fatalf("inventory: %+v %v", i, err)
	}
	if h.MemorySourcesGeneration() == gen {
		t.Fatal("purge did not invalidate the cache generation")
	}
	i, err = memorypurge.ArchiveDone(ctx, st, i.Tombstone, assistantwire.KBForgotten{})
	if err != nil {
		t.Fatal(err)
	}
	i, err = memorypurge.ResumeEngines(ctx, st, i, h.resolvePurgeEngine)
	if err != nil || i.Phase != assistantwire.PurgeComplete {
		t.Fatalf("unexposed legacy provider blocked: %+v %v", i, err)
	}
	reads := h.MemorySourceReads(ctx, bounds)
	if len(reads) != 1 || reads[0].Err != nil || len(reads[0].Pages) == 0 {
		t.Fatalf("legacy provider lost unrelated data: %+v", reads)
	}
}

func TestMemorySourceForgettingLocalFileKeepsLegacyRecall(t *testing.T) {
	h, _ := extensionTestHub(t)
	installForTest(t, h, memorySourcePackage(t))
	ctx := t.Context()
	bounds := MemoryReadBounds{PageLimit: 200, ReadTimeout: time.Second * 10, TotalMost: 1 << 20, CallTimeout: time.Second * 3, AnswerMost: 1 << 20}
	available := func() bool {
		reads := h.MemorySourceReads(ctx, bounds)
		return len(reads) == 1 && reads[0].Err == nil && len(reads[0].Pages) > 0
	}
	waitLong(t, "memory source read", available)
	st := memorypurge.StoreOf(h.store)
	i, err := memorypurge.Accept(ctx, st, "forget-note", assistantwire.PurgeSelector{
		Artifact: &assistantwire.PurgeArtifact{ID: "note", Machine: "example", Scope: "default", Name: "note.md"},
	}, nil)
	if err != nil || len(i.Receipts) != 0 {
		t.Fatalf("a local file required an extension receipt: %+v %v", i, err)
	}
	if !available() {
		t.Fatal("legacy source was quarantined while the local file was being removed")
	}
	i, err = memorypurge.ArtifactDone(ctx, st, i.Tombstone)
	if err != nil || i.Phase != assistantwire.PurgeComplete || !available() {
		t.Fatalf("legacy source was quarantined after the local file was removed: %+v %v", i, err)
	}
	// This legacy reader has never received archive writes.
	c, err := memorypurge.Accept(ctx, st, "forget-connector", assistantwire.PurgeSelector{Source: "connector"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memorypurge.ArchiveDone(ctx, st, c.Tombstone, assistantwire.KBForgotten{}); err != nil {
		t.Fatal(err)
	}
	if reads := h.MemorySourceReads(ctx, bounds); len(reads) != 1 || reads[0].Err != nil || len(reads[0].Pages) == 0 {
		t.Fatalf("legacy source blocked after a connector deletion: %+v", reads)
	}
}

// serveMemorySourceExtensionForTest is a fake memory extension's program: memory.entries answers two pages of fake
// entries, the second after the cursor "page-2".
func serveMemorySourceExtensionForTest() {
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{ID: "qa-memory", Version: "1.0.0",
		Namespaces: map[string]pserve.Handler{
			"memory": func(_ context.Context, method string, params json.RawMessage) (any, error) {
				if method != "entries" {
					return nil, pserve.UnknownMethod(method)
				}
				var p wire.MemoryEntriesParams
				_ = json.Unmarshal(params, &p)
				if p.After == "page-2" {
					return wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
						{ID: "qa-finance", Text: "qa: quarterly budget envelope totals", Status: "active", OriginSpace: "qa-finance", Categories: []string{"finance"}},
					}}, nil
				}
				return wire.MemoryEntriesResult{Tagged: true, HasMore: true, After: "page-2", Entries: []wire.MemoryEntry{
					{ID: "qa-plain", Text: "qa: notes are written in short lines", Status: "active", Standing: true, OriginSpace: "qa-plain"},
				}}, nil
			}}})
}

// memorySourcePackage is a fake memory extension: memory_sources, and the text outlets it had before it declared it
// (package instructions, a project's context and the Inbox's), each saying "qa-memory-outlet".
func memorySourcePackage(t *testing.T) string {
	dir := t.TempDir()
	self, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bin", "memory"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=memory exec "+self+" \"$@\"\n"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "assistant"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "assistant", "about.md"), []byte("qa-memory-outlet: the user likes short answers.\n"), 0o644)
	manifest := fmt.Sprintf(`{"manifest_version": 1, "id": "qa-memory", "name": "QA Memory", "version": "1.0.0",
		"engines": {"plugin_protocol": 1}, "runtime": {"command": {%q: "bin/memory"}},
		"contributes": {"memory_sources": [{"id": "memory", "name": "QA memory"}],
			"prompts": [{"id": "about", "kind": "instructions", "file": "assistant/about.md"},
				{"id": "projects", "kind": "project_context", "source": "data", "dir": "agent/projects"},
				{"id": "inbox", "kind": "inbox_context", "file": "inbox/context.md", "never_quote": "inbox/never_quote.txt"}]}}`,
		runtime.GOOS+"-"+runtime.GOARCH)
	_ = os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644)
	return dir
}

// An extension that declares memory_sources: the install page says so, the manager reads its entries page by page,
// and its text outlets (instructions, project context, Inbox context) no longer reach the prompts, while the same
// outlets of an extension that does not declare it still do. The sentences a draft must not repeat still count.
func TestMemorySourceOutlets(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	ctx := context.Background()

	// Prompt ids of its own: the registry refuses an id another installed extension contributes (#13649).
	plain := declarativePackage(t, `{"manifest_version": 1, "id": "qa-notes", "name": "QA Notes", "version": "1.0.0", "contributes": {
		"prompts": [{"id": "notes-about", "kind": "instructions", "file": "assistant/about.md"},
			{"id": "notes-projects", "kind": "project_context", "source": "data", "dir": "agent/projects"},
			{"id": "notes-inbox", "kind": "inbox_context", "file": "inbox/context.md"}]}}`)
	_ = os.MkdirAll(filepath.Join(plain, "assistant"), 0o755)
	_ = os.WriteFile(filepath.Join(plain, "assistant", "about.md"), []byte("qa-notes-outlet: notes go in the weekly file.\n"), 0o644)
	installForTest(t, h, plain)

	mem := memorySourcePackage(t)
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source": "dir:`+mem+`"}`)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, pv)
	}
	if !strings.Contains(fmt.Sprint(pv["permissions"]), "memory_source") {
		t.Fatalf("the install page says the hub reads its memory: %v", pv["permissions"])
	}
	if c, body := call(t, mux, "POST", "/api/v1/extensions/-/install", master, fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); c != 200 {
		t.Fatalf("install: %d %v", c, body)
	}
	for _, id := range []string{"qa-notes", "qa-memory"} {
		data := h.extensions.reg.DataDir(id)
		mustWrite(t, filepath.Join(data, "agent", "projects", "qa-plain.md"), id+"-outlet: builds run at night.\n")
		mustWrite(t, filepath.Join(data, "inbox", "context.md"), id+"-outlet: the user answers briefly.\n")
	}
	mustWrite(t, filepath.Join(h.extensions.reg.DataDir("qa-memory"), "inbox", "never_quote.txt"), "Thinks the vendor is unreliable\n")

	bounds := MemoryReadBounds{PageLimit: 200, ReadTimeout: 2 * time.Minute, TotalMost: 128 << 20, CallTimeout: 5 * time.Second, AnswerMost: 1 << 20}
	var reads []MemorySourceRead
	waitLong(t, "the memory source read", func() bool {
		reads = h.MemorySourceReads(ctx, bounds)
		return len(reads) == 1 && reads[0].Err == nil
	})
	if r := reads[0]; r.Extension != "qa-memory" || r.Contribution != "memory" || r.Name != "QA Memory" || len(r.Pages) != 2 ||
		r.Pages[0].Entries[0].ID != "qa-plain" || !r.Pages[0].Entries[0].Standing || r.Pages[1].Entries[0].ID != "qa-finance" {
		t.Fatalf("read %+v", r)
	}
	gen := h.MemorySourcesGeneration()

	got := h.extensions.extensionInstructions(ctx, "")
	if !strings.Contains(got, "qa-notes-outlet") || strings.Contains(got, "qa-memory-outlet") {
		t.Errorf("instructions: %q", got)
	}
	blocks := h.extensions.projectContext([]string{"qa-plain"})
	if len(blocks) != 1 || blocks[0].Extension != "qa-notes" {
		t.Errorf("project context: %+v", blocks)
	}
	inbox := h.extensions.inboxContext()
	if len(inbox.Blocks) != 1 || inbox.Blocks[0].Extension != "qa-notes" || strings.Join(inbox.NeverQuote, "|") != "Thinks the vendor is unreliable" {
		t.Errorf("Inbox context: %+v", inbox)
	}

	// Switched off, its contribution is not read; its outlets stay withheld, as it still declares the contribution.
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/qa-memory/-/contributions/memory_sources/memory", master, `{"enabled": false}`); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitLong(t, "the generation moved and the contribution is not read", func() bool {
		return h.MemorySourcesGeneration() != gen && len(h.MemorySourceReads(ctx, bounds)) == 0
	})
	if got := h.extensions.extensionInstructions(ctx, ""); strings.Contains(got, "qa-memory-outlet") {
		t.Errorf("switched off: its instructions came back: %q", got)
	}
}

// fakeMemoryCaller answers memory.entries from pages by the cursor it is asked with ("" the first), or err.
type fakeMemoryCaller struct {
	pages   map[string]json.RawMessage
	err     error
	asked   []string
	contrib string
}

func (f *fakeMemoryCaller) Call(ctx context.Context, method string, params, out any) error {
	p := params.(wire.MemoryEntriesParams)
	f.asked = append(f.asked, p.After)
	wantContrib := f.contrib
	if wantContrib == "" {
		wantContrib = "memory"
	}
	if method != "memory.entries" || p.Contribution != wantContrib || p.Limit != 200 {
		return fmt.Errorf("asked %s %+v", method, p)
	}
	if f.err != nil {
		if errors.Is(f.err, context.DeadlineExceeded) {
			<-ctx.Done()
			return ctx.Err()
		}
		return f.err
	}
	*(out.(*json.RawMessage)) = f.pages[p.After]
	return nil
}

func memoryTestBounds() MemoryReadBounds {
	return MemoryReadBounds{PageLimit: 200, ReadTimeout: 2 * time.Minute, TotalMost: 128 << 20, CallTimeout: 50 * time.Millisecond, AnswerMost: 1 << 20}
}

// Existing plugins still receive only contribution, limit and after. Short pages are followed too, through pools
// larger than the old five-page limit, without treating a full prefix as the complete source.
func TestMemoryConnector(t *testing.T) {
	mk := func(id, contributes string) *extension.Extension {
		m := &extension.Manifest{ID: id, Name: id}
		_ = json.Unmarshal([]byte(contributes), &m.Contributes)
		return &extension.Extension{Record: extension.Record{ID: id, Enabled: true}, Manifest: m, Full: m}
	}
	memory := mk("qa-memory", `{"memory_sources": [{"id": "memory", "name": "QA memory"}], "connectors": [{"id": "qamem", "name": "QA", "capabilities": ["tools"]}]}`)
	other := mk("qa-other", `{"connectors": [{"id": "qaother", "name": "QA", "capabilities": ["tools"]}]}`)
	if !extension.DeclaresMemorySources(memory) || extension.DeclaresMemorySources(other) {
		t.Fatal("declares")
	}
	if !memoryhost.MemoryConnectorIn([]*extension.Extension{other, memory}, "qamem") || memoryhost.MemoryConnectorIn([]*extension.Extension{other, memory}, "qaother") {
		t.Error("memoryConnectorIn")
	}
}

// memReadConnector is a fake connector with two read tools: <id>_read only the assistant gets, <id>_agentread the
// coding agents get too.
type memReadConnector struct {
	id    string
	calls int
}

func (c *memReadConnector) ID() string   { return c.id }
func (c *memReadConnector) Name() string { return "QA" }
func (c *memReadConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapTools}, AgentTools: []string{c.id + "_agentread"}}
}
func (c *memReadConnector) Tools() []proto.Tool {
	return []proto.Tool{{Name: c.id + "_read", Description: "qa: read"}, {Name: c.id + "_agentread", Description: "qa: read for agents"}}
}
func (c *memReadConnector) Call(context.Context, string, json.RawMessage) (string, error) {
	c.calls++
	return "qa: entries", nil
}

// memorySourceRegistry is an extension registry holding manifests, each a fake extension's contributes.
func memorySourceRegistry(t *testing.T, contributes map[string]string) *extension.Registry {
	t.Helper()
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	for id, c := range contributes {
		m := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: id, Name: id, Version: "1.0.0",
			Engines: extension.Engines{ExtensionProtocol: extension.Protocol}, Runtime: &extension.Runtime{Command: extension.Command{Path: id}}}
		if err := json.Unmarshal([]byte(c), &m.Contributes); err != nil {
			t.Fatal(err)
		}
		if err := m.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := reg.AddBuiltin(m, "/opt/"+id, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return reg
}

func memoryOutletManager(t *testing.T) *Manager {
	t.Helper()
	h := newTestManager(t)
	h.connectors = connector.NewRegistry(nil)
	h.extensions = newExtensions(t.TempDir(), nil, h.logf)
	h.extensions.reg = memorySourceRegistry(t, map[string]string{
		"qa-memory": `{"memory_sources": [{"id": "memory", "name": "QA memory"}], "connectors": [{"id": "qamem", "name": "QA", "capabilities": ["tools"]}],
			"ui": [{"id": "lists", "title": "Lists", "placement": "extension_page"}],
			"prompts": [{"id": "review-list", "kind": "quick", "title": "Review", "text": "Review this list."}],
			"skills": [{"id": "memory-docs", "source": "data", "dir": "skills"}],
			"mcp_servers": [{"id": "qamemrecall", "command": "qa-memory", "args": ["mcp"]}]}`,
		"qa-other": `{"connectors": [{"id": "qaother", "name": "QA", "capabilities": ["tools"]}],
			"skills": [{"id": "other-docs", "source": "data", "dir": "skills"}],
			"mcp_servers": [{"id": "qaotherrecall", "command": "qa-other", "args": ["mcp"]}]}`,
	})
	for _, id := range []string{"qa-memory", "qa-other"} {
		mustWrite(t, filepath.Join(h.extensions.reg.DataDir(id), "skills", id, "SKILL.md"), "# "+id+"\n")
	}
	for _, id := range []string{"qamem", "qaother"} {
		if err := h.addConnector(&memReadConnector{id: id}); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func TestMemoryWithheldTools(t *testing.T) {
	manager := memoryOutletManager(t)
	registry := manager.extensions.reg
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("export=%t", enabled), func(t *testing.T) {
			if err := registry.SetContribution(t.Context(), "qa-memory", "memory_sources", "memory", enabled, "test"); err != nil {
				t.Fatal(err)
			}
			if sources := registry.MemorySources(); len(sources) != 1 || sources[0].On != enabled {
				t.Fatalf("expected a declared source with export=%t, got %+v", enabled, sources)
			}
			assertUnboundAssistantOutlets(t, manager)
		})
	}
}

func TestWorkspaceContractKeepsUnboundAssistantIsolated(t *testing.T) {
	manager := memoryOutletManager(t)
	registry := manager.extensions.reg
	if err := registry.SetContribution(t.Context(), "qa-memory", "memory_sources", "memory", false, "test"); err != nil {
		t.Fatal(err)
	}
	example := func(definition string) []byte {
		t.Helper()
		raw, err := os.ReadFile("../../../schema/extension/examples/plugin/" + definition + ".checklist.json")
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	scope, err := registry.SnapshotExact("qa-memory").ParseConversationScope(example("ConversationScope"))
	if err != nil {
		t.Fatal(err)
	}
	intent, err := scope.ParseIntent("lists", example("ConversationIntent"))
	if err != nil || intent.PromptID != "review-list" || intent.ObjectRef != "obj_7f2a" || intent.ContextRef != "ctx_91bd" {
		t.Fatalf("open checklist: %+v, %v", intent, err)
	}
	read, err := scope.CheckTarget("checklist", "obj_7f2a", wire.WorkspaceOperationRead)
	if err != nil {
		t.Fatal(err)
	}
	projection, err := read.ParseProjection("ctx_91bd", example("WorkspaceProjection"))
	if err != nil || projection.Provenance != "reference" || len(projection.Entries) != 1 || len(projection.NotAttached) != 1 {
		t.Fatalf("read checklist: %+v, %v", projection, err)
	}
	write, err := scope.CheckTarget("checklist", "obj_7f2a", wire.WorkspaceOperationProposeUpdate)
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := write.ParseApplyRequest("req_38ca", projection.Revision, example("WorkspaceApplyRequest"))
	if err != nil || proposal.Operations[0].EntryID != projection.Entries[0].EntryID {
		t.Fatalf("propose checklist change: %+v, %v", proposal, err)
	}
	if _, err := extension.ParseWorkspaceApplyResult(proposal, example("WorkspaceApplyResult")); err != nil {
		t.Fatal(err)
	}
	result, handled := manager.CallTool(t.Context(), "qa-machine", "qa-main", "qamem_read", example("ConversationIntent"), true)
	if !handled || !result.IsError {
		t.Fatalf("an intent in tool arguments bypassed the unbound session's filter: %+v", result)
	}
	assertUnboundAssistantOutlets(t, manager)
}

func assertUnboundAssistantOutlets(t *testing.T, h *Manager) {
	t.Helper()
	ctx := t.Context()
	names := func(tools []proto.Tool) string {
		var out []string
		for _, tl := range tools {
			out = append(out, tl.Name)
		}
		return strings.Join(out, ",")
	}
	agents, assistantOnly := h.AgentTools(ctx, true)
	offered := append(slices.Clone(agents), assistantOnly...)
	for _, name := range []string{"qamem_read", "qamem_agentread"} {
		if slices.ContainsFunc(offered, func(tl proto.Tool) bool { return tl.Name == name }) {
			t.Errorf("%s offered in the assistant's conversations: %s", name, names(offered))
		}
	}
	for _, name := range []string{"qaother_read", "qaother_agentread"} {
		if !slices.ContainsFunc(offered, func(tl proto.Tool) bool { return tl.Name == name }) {
			t.Errorf("%s not offered in the assistant's conversations: %s", name, names(offered))
		}
		result, handled := h.CallTool(ctx, "qa-machine", "qa-main", name, json.RawMessage(`{}`), true)
		if !handled || result.IsError || len(result.Content) != 1 || result.Content[0].Text != "qa: entries" {
			t.Errorf("ordinary read %s: %+v, handled=%t", name, result, handled)
		}
	}
	if agents, _ := h.AgentTools(ctx, false); names(agents) != "qamem_agentread,qaother_agentread" {
		t.Errorf("coding agents' tools = %s", names(agents))
	}
	for _, name := range []string{"qamem_read", "qamem_agentread"} {
		if res, handled := h.CallTool(ctx, "qa-machine", "qa-main", name, json.RawMessage(`{}`), true); !handled || !res.IsError {
			t.Errorf("%s called in an assistant conversation: %+v %v", name, res, handled)
		}
	}
	if calls := h.connectors.Get("qamem").(*memReadConnector).calls; calls != 0 {
		t.Errorf("withheld reads reached the connector %d times", calls)
	}
	if local, _ := h.extensions.dataSkillsOf(h.extensions.reg.Get("qa-memory")); len(local) != 1 || local[0].Name != "qa-memory" {
		t.Fatalf("expected a published data skill before Assistant filtering: %+v", local)
	}
	if skills := h.extensions.extensionSkills(""); len(skills) != 1 || skills[0].Extension != "qa-other" || string(skills[0].Files["SKILL.md"]) != "# qa-other\n" {
		t.Errorf("only the ordinary extension's data skill should reach the Assistant: %+v", skills)
	}
	var servers []string
	for _, s := range h.extensions.assistantMCPServers() {
		servers = append(servers, s.ID)
	}
	if got := strings.Join(servers, ","); got != "qaotherrecall" {
		t.Errorf("assistant MCP servers = %s", got)
	}
}
