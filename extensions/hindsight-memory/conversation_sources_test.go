package main

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/sdk/go/wire"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Run against the staged package or a checkout with the official dependencies installed.
func TestConversationOfficialSourceContract(t *testing.T) {
	script := os.Getenv("CONVERSATION_SCRIPT")
	if script == "" {
		script = "assets/conversations/run.mjs"
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(script), "node_modules", "@vectorize-io", "hindsight-client")); err != nil {
		t.Skip("install the optional conversation dependencies first")
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/" {
			w.WriteHeader(404)
			return
		}
		if r.URL.Path != "/v1/default/banks/example/memories/recall" {
			t.Errorf("unexpected path")
			w.WriteHeader(404)
			return
		}
		var q struct {
			Query, Budget string
			Min           json.RawMessage `json:"min_scores"`
			Max           int             `json:"max_tokens"`
			Types         []string
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil || q.Budget != "mid" || q.Max != 4096 || len(q.Types) != 3 {
			t.Errorf("recall settings changed")
		}
		if q.Query == "with floor" {
			if string(q.Min) != `{"final":0.25}` {
				t.Errorf("missing final score floor: %s", q.Min)
			}
		} else if q.Min != nil {
			t.Error("unexpected min_scores")
		}
		src := map[string]any{"id": "raw", "document_id": "conversation:root", "chunk_id": "chunk", "type": "world", "text": "blue", "metadata": map[string]string{"project": "atlas", "conversation": "root"}}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"results": []any{
				src,
				map[string]any{"id": "no-source", "type": "world", "text": "ignored"},
				map[string]any{"id": "partial", "type": "observation", "source_fact_ids": []string{"raw", "absent"}, "text": "missing evidence"},
				map[string]any{"id": "complete", "type": "observation", "source_fact_ids": []string{"raw"}, "text": "blue again"},
			},
			"source_facts": map[string]any{"raw": src},
			"chunks":       map[string]any{"chunk": map[string]any{"text": `{"role":"user","content":"blue","timestamp":"2020-01-02T10:00:00Z"}`}},
		})
	}))
	defer s.Close()
	run := nodeRunner(script)
	in := conversationInput{Endpoint: s.URL, Bank: "example", Projects: []string{"atlas"}, Query: "color"}
	entries, err := run(context.Background(), in)
	if err != nil || len(entries) != 2 || entries[0].SourceRef != "conversation:root" || entries[0].Project != "atlas" || entries[0].UpdatedAt != "2020-01-02T10:00:00Z" || !entries[1].Observation || len(entries[1].SourceRefs) != 1 {
		t.Fatalf("source projection: %v %v", entries, err)
	}
	in.Query = "with floor"
	floor := 0.25
	in.RecallMinScore = &floor
	in.Worker = []string{"other"}
	if entries, err = run(t.Context(), in); err != nil || len(entries) != 0 {
		t.Fatal("worker received another project")
	}
	in.Worker = []string{"atlas"}
	in.Forget = []string{"root"}
	if entries, err = run(t.Context(), in); err != nil || len(entries) != 0 {
		t.Fatal("revoked document delivered")
	}
}

func TestConversationSharedProjects(t *testing.T) {
	script := os.Getenv("CONVERSATION_SCRIPT")
	if script == "" {
		script = "assets/conversations/run.mjs"
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(script), "node_modules", "@vectorize-io", "hindsight-client")); err != nil {
		t.Skip("install optional conversation dependencies first")
	}
	projects := []string{"atlas", "reef"}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.WriteHeader(404)
			return
		}
		var body struct {
			Tags  []string
			Match string `json:"tags_match"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Tags) != 2 || body.Tags[0] != "project:atlas" || body.Tags[1] != "project:reef" || body.Match != "any_strict" {
			t.Error("wrong project tags")
		}
		var hits []any
		for id, project := range map[string]string{"alpha": "atlas", "beta": "reef", "main": "", "private": "other"} {
			hits = append(hits, map[string]any{"id": id, "document_id": "conversation:" + id, "chunk_id": "chunk", "type": "world", "text": "fact", "metadata": map[string]string{"project": project, "conversation": id}})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"results": hits, "chunks": map[string]any{"chunk": map[string]string{"text": `{"role":"user","timestamp":"2020-01-02T10:00:00Z"}`}}})
	}))
	defer s.Close()
	c := &conversations{input: conversationInput{Endpoint: s.URL, Bank: "example", Projects: projects}, run: nodeRunner(script)}
	p := entriesV2Params("", nil, "query")
	p.Scope, p.Visibility, p.CallerScene, p.AllSharedProjects = "worker", "shared", "work_space", true
	ch := c.lookup(t.Context(), p)
	if ch == nil {
		t.Fatal("shared project lookup skipped")
	}
	got := <-ch
	want := map[string]string{"atlas": "conversation:alpha", "reef": "conversation:beta"}
	if len(got) != 2 {
		t.Fatalf("got %d shared entries", len(got))
	}
	for _, e := range got {
		if e.Visibility != "shared" || e.SourceRef == "" || e.SourceRef != want[e.Project] || e.Where == nil || e.Where.Mode != "limited" || len(e.Where.Places) != 1 || e.Where.Places[0].Kind != "project" || string(e.Where.Places[0].ID) != e.Project {
			t.Fatal("invalid shared source or location")
		}
		delete(want, e.Project)
	}
	c.input.Projects = nil
	if c.lookup(t.Context(), p) != nil {
		t.Fatal("empty grant")
	}
}

func TestConversationInterruptedConfig(t *testing.T) {
	script := os.Getenv("CONVERSATION_SCRIPT")
	if script == "" {
		script = "assets/conversations/run.mjs"
		if _, err := os.Stat("assets/conversations/node_modules/@vectorize-io/hindsight-client"); os.IsNotExist(err) {
			t.Skip("install optional conversation dependencies first")
		}
	}
	for _, state := range []string{"missing", "partial"} {
		t.Run(state, func(t *testing.T) {
			root := t.TempDir()
			for _, id := range []string{"broken", "other"} {
				dir := filepath.Join(root, id)
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				config := `{"retainMetadata":{"project":"old"}}`
				if id == "broken" {
					if state == "missing" {
						continue
					}
					config = `{"retainMetadata":`
				}
				if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0600); err != nil {
					t.Fatal(err)
				}
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "DELETE" || r.URL.Path != "/v1/default/banks/example/documents/conversation:other" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer s.Close()
			in := conversationInput{Endpoint: s.URL, Bank: "example", Root: root, Rows: []conversationRow{}}
			if _, err := nodeRunner(script)(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, "other")); !os.IsNotExist(err) {
				t.Fatal("interrupted config blocked cleanup of another conversation")
			}
		})
	}
}

func conversationScript(t *testing.T) string {
	t.Helper()
	if script := os.Getenv("CONVERSATION_SCRIPT"); script != "" {
		return script
	}
	if _, err := os.Stat("assets/conversations/node_modules/@vectorize-io/hindsight-client"); os.IsNotExist(err) {
		t.Skip("install optional conversation dependencies first")
	}
	return "assets/conversations/run.mjs"
}

func TestConversationLeaderTags(t *testing.T) {
	for _, scene := range []string{"owner_leader", "owner_main"} {
		t.Run(scene, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					w.WriteHeader(404)
					return
				}
				var q struct {
					Tags  []string
					Match string `json:"tags_match"`
				}
				if json.NewDecoder(r.Body).Decode(&q) != nil {
					t.Error("invalid recall")
				}
				if scene == "owner_leader" {
					if len(q.Tags) != 1 || q.Tags[0] != "project:atlas" || q.Match != "any_strict" {
						t.Errorf("wrong project query: %+v", q)
					}
				} else if len(q.Tags) > 0 {
					t.Error("main query restricted")
				}
				var hits []any
				for id, project := range map[string]string{"a": "atlas", "b": "reef", "c": ""} {
					hits = append(hits, map[string]any{"id": id, "document_id": "conversation:" + id, "chunk_id": "chunk", "type": "world", "text": "fact", "metadata": map[string]string{"project": project, "conversation": id}})
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"results": hits, "chunks": map[string]any{"chunk": map[string]string{"text": `{"role":"user","timestamp":"2020-01-02T10:00:00Z"}`}}})
			}))
			defer s.Close()
			c := &conversations{input: conversationInput{Endpoint: s.URL, Bank: "example", Projects: []string{"atlas", "reef"}}, run: nodeRunner(conversationScript(t))}
			p := entriesV2Params("", nil, "query")
			p.Scope, p.Visibility, p.CallerScene, p.Project = "owner", "private", wire.MemoryCallerScene(scene), "atlas"
			ch := c.lookup(t.Context(), p)
			if ch == nil {
				t.Fatal("owner query skipped")
			}
			rows := <-ch
			if scene == "owner_leader" && (len(rows) != 1 || rows[0].Project != "atlas") || scene == "owner_main" && len(rows) != 3 {
				t.Fatalf("wrong result count: %d", len(rows))
			}
			for _, r := range rows {
				if r.Visibility != "private" {
					t.Fatal("owner visibility changed")
				}
			}
		})
	}
}

func TestConversationSkipUnsupportedID(t *testing.T) {
	seen := make(chan string, 2)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		seen <- r.Method + " " + r.URL.Path
		w.WriteHeader(204)
	}))
	defer s.Close()
	in := conversationInput{Endpoint: s.URL, Bank: "example", Root: t.TempDir(), Rows: []conversationRow{{ID: "opaque/id"}, {ID: "valid"}}}
	if _, err := nodeRunner(conversationScript(t))(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || <-seen != "DELETE /v1/default/banks/example/documents/conversation:valid" {
		t.Fatal("valid row did not sync independently")
	}
}

func TestConversationChunkBudget(t *testing.T) {
	budget := make(chan int, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct {
			Include struct {
				Chunks struct {
					MaxTokens int `json:"max_tokens"`
				} `json:"chunks"`
			} `json:"include"`
		}
		if r.URL.Path != "/v1/default/banks/example/memories/recall" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid recall request")
		}
		budget <- req.Include.Chunks.MaxTokens
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	defer s.Close()
	in := conversationInput{Endpoint: s.URL, Bank: "example", Query: "question"}
	if _, err := nodeRunner(conversationScript(t))(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	close(budget)
	if got := <-budget; got != 32768 {
		t.Fatalf("include.chunks.max_tokens = %d, want 32768", got)
	}
}

func TestConversationVoiceAttribution(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true,"operation_id":"example"}`))
	}))
	defer s.Close()
	in := conversationInput{Endpoint: s.URL, Bank: "example", Root: t.TempDir(), Rows: []conversationRow{{
		ID: "voice", Messages: []wire.AssistantMessage{
			{Role: "user", Via: "voice", Text: "delegated task", Spoken: []string{"first", "second"}},
			{Role: "user", Via: "voice", Text: "assistant wording"},
			{Role: "user", Text: "typed"},
		},
	}}}
	if _, err := nodeRunner(conversationScript(t))(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(in.Root, "voice", "turns.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d := json.NewDecoder(f)
	for _, want := range [][2]string{{"user", "first\nsecond"}, {"assistant", "assistant wording"}, {"user", "typed"}} {
		var row struct {
			Type    string
			Message struct{ Role, Content string }
		}
		if err := d.Decode(&row); err != nil || row.Type != want[0] || row.Message.Role != want[0] || row.Message.Content != want[1] {
			t.Fatalf("unexpected attribution: %+v, %v", row, err)
		}
	}
	if d.More() {
		t.Fatal("unexpected extra turn")
	}
}
