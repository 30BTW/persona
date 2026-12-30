package kbtools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

type crossProjectHost struct {
	*fakeHost
	enabled bool
}

func (h *crossProjectHost) WorkerCrossProjectSearch(context.Context) bool { return h.enabled }

func projectHit(slug string) wire.MemoryEntry {
	return wire.MemoryEntry{ID: slug, Layer: "fact", Status: "active", Text: "Browser gate for " + slug, SourceRef: "project:" + slug, Subjects: []string{"project:" + slug}, Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: wire.MemoryPlaceID(slug)}}}}
}

func TestWorkerAsksAboutAnotherProject(t *testing.T) {
	const question = "Which PR does Beta use for its browser gate?"
	h := newHost(t)
	var hits []wire.MemoryEntry
	for _, tc := range []struct{ slug, answer string }{
		{"beta", "Beta uses PR 202 for the browser gate."},
		{"gamma", "Gamma uses PR 303 for the browser gate."},
		{"atlas", "Atlas uses PR 101 for the browser gate."},
	} {
		if _, err := h.e.ApplyUser(kb.KindProject, tc.slug, kb.UserUpdate{Update: kb.Update{Summary: tc.answer}}); err != nil {
			t.Fatal(err)
		}
		hit := projectHit(tc.slug)
		hit.Text = tc.answer
		hits = append(hits, hit)
	}
	calls := 0
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, owner bool) []wire.MemoryEntriesResult {
		calls++
		if owner || p.Query != question || !p.AllSharedProjects || len(p.Projects) > 0 {
			t.Fatal(p)
		}
		return []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: true, Entries: hits}}
	})
	c := NewWithSync(h, reader, WithWorkerCrossProjectSearch(func(context.Context) bool { return true }))
	search := c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)
	raw, err := json.Marshal(map[string]string{"query": question, "scope": "memory"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	result := (&knowledge.Component{}).AgentKnowledgeCall(t.Context(), assistantwire.KBAgentSearch, raw, false, false, search)
	elapsed := time.Since(start)
	var out struct {
		Status  string                       `json:"memory_status"`
		Results []assistantwire.KBAgentMatch `json:"results"`
	}
	if result.IsError || len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].Text), &out) != nil || out.Status != "ok" || len(out.Results) != 3 || calls != 1 || elapsed >= semanticSearchTimeout {
		t.Fatalf("calls=%d elapsed=%s result=%+v", calls, elapsed, result)
	}
	t.Logf("calls=%d elapsed=%s results=%q", calls, elapsed, []string{out.Results[0].Text, out.Results[1].Text, out.Results[2].Text})
	for i, want := range []string{"[project:atlas] Atlas uses PR 101 for the browser gate.", "[project:beta] Beta uses PR 202 for the browser gate.", "[project:gamma] Gamma uses PR 303 for the browser gate."} {
		if out.Results[i].Text != want {
			t.Fatalf("result %d: %q", i, out.Results[i].Text)
		}
	}
}

func TestWorkerCrossProjectSearch(t *testing.T) {
	h := &crossProjectHost{newHost(t), true}
	for _, slug := range []string{"atlas", "beta", "gamma"} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Browser gate"}}); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		raw, _ := json.Marshal(p)
		all := strings.Contains(string(raw), `"all_shared_projects":true`)
		if private {
			t.Fatal("private read")
		}
		var hits []wire.MemoryEntry
		if all {
			hits = []wire.MemoryEntry{projectHit("gamma"), projectHit("atlas"), projectHit("beta")}
		} else if len(p.Projects) != 1 || p.Projects[0] != "atlas" {
			t.Fatalf("bad local query %s", raw)
		}
		return []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: all, Entries: hits}}
	})
	c := NewWithSync(h, reader, WithWorkerCrossProjectSearch(h.WorkerCrossProjectSearch))
	var audit string
	search := c.WorkerSearch(&platformtest.MemStore{}, func(context.Context) (string, string) { return "task", "atlas" }, func(f string, args ...any) { audit = fmt.Sprintf(f, args...) })
	start := time.Now()
	rows, status, _ := search(t.Context(), "Which browser gate applies?")
	if len(rows) != 3 || status != "ok" || calls != 1 || time.Since(start) >= semanticSearchTimeout {
		t.Fatalf("hits=%d status=%s calls=%d %s", len(rows), status, calls, audit)
	}
	for i, slug := range []string{"atlas", "gamma", "beta"} {
		if !strings.Contains(rows[i].Text, "project:"+slug) {
			t.Fatal(rows)
		}
	}
	t.Log(audit)
	if got := c.HandoffFacts(t.Context(), "browser gate", "atlas", "en", func(context.Context) bool { return true }); len(got) != 0 {
		t.Fatal(got)
	}
	h.enabled = false
	if got, _, _ := search(t.Context(), "browser gate"); len(got) != 0 || calls != 3 {
		t.Fatal(got, calls)
	}
}

func TestWorkerCrossProjectBoundaries(t *testing.T) {
	h := &crossProjectHost{newHost(t), true}
	h.e.Store.RecordSourceEvents = func() bool { return true }
	for _, slug := range []string{"atlas", "beta", "gamma", "restricted", "local", "archived", "retired", "no-evidence"} {
		p := &kb.Project{Slug: slug, Name: slug, Status: "active"}
		switch slug {
		case "restricted":
			p.SensitiveCategories = []string{"health"}
		case "local":
			p.LocalOnly = true
		case "archived":
			p.Chats = []string{"missing-chat"}
		}
		if err := h.e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
		if slug != "no-evidence" {
			if err := h.e.Store.PutSummary(kb.KindProject, slug, "Browser gate"); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.e.ArchiveFence = func() []kb.ArchiveExclusion { return []kb.ArchiveExclusion{kb.ExcludeArchive("removed", nil)} }
	if err := h.e.AppendProjectMemory("retired", kb.ProjectMemoryRecord{ID: "old", Type: kb.ProjectMemoryDecision, Decision: "Previous gate", Verification: kb.ProjectMemoryAccepted}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.RetireProjectMemory("retired", "old", "obsolete", kb.ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Private", Body: "Private rule", Tags: []string{kb.RememberTag}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, slug string
		allow      bool
	}{
		{"shared", "beta", true}, {"personal", "beta", false}, {"local-only", "local", false}, {"sensitive-project", "restricted", false}, {"sensitive-category", "beta", false}, {"archived", "archived", false}, {"unshared", "beta", false}, {"unknown", "missing", false}, {"unknown-ref", "beta", false}, {"no-evidence", "no-evidence", false}, {"revoked-decision", "retired", false}, {"mixed", "beta", false}, {"both-shared", "beta", true}, {"outward", "beta", false}, {"credential", "beta", false}, {"privacy", "beta", false}, {"location", "beta", false}, {"subject", "beta", false}, {"revoke-before-delivery", "beta", false}, {"disable-before-delivery", "beta", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hit := projectHit(tc.slug)
			h.enabled = true
			h.outward = tc.name == "outward"
			switch tc.name {
			case "personal":
				hit.Domain = "life"
			case "sensitive-category":
				hit.Categories = []string{"health"}
			case "unshared":
				hit.SourceRef = "shared:" + retainedRememberID
			case "unknown-ref":
				hit.SourceRef = "external:foreign.md"
			case "revoked-decision":
				hit.Text = "Previous gate"
			case "mixed":
				hit.SourceRefs = []string{"project:beta", "project:local"}
			case "both-shared", "revoke-before-delivery":
				hit.SourceRefs = []string{"project:beta", "project:gamma"}
			case "credential":
				hit.Text = "webhook secret"
			case "privacy":
				hit.Text = "medical diagnosis"
			case "location":
				hit.Where = projectHit("atlas").Where
			case "subject":
				hit.Subjects = append(hit.Subjects, "project:local")
			}
			calls, grants := 0, 0
			reader := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
				calls++
				if !p.AllSharedProjects || len(p.Projects) != 0 || private {
					t.Fatal(p)
				}
				return []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: true, Entries: []wire.MemoryEntry{hit}}}
			})
			auth := func(context.Context) (string, string) {
				grants++
				if grants == 2 {
					switch tc.name {
					case "revoke-before-delivery":
						if err := h.e.Store.PutProject(&kb.Project{Slug: "gamma", Status: "active", LocalOnly: true}); err != nil {
							t.Fatal(err)
						}
					case "disable-before-delivery":
						h.enabled = false
					}
				}
				return "task", "atlas"
			}
			var trace string
			search := NewWithSync(h, reader, WithWorkerCrossProjectSearch(h.WorkerCrossProjectSearch)).WorkerSearch(&platformtest.MemStore{}, auth, func(f string, args ...any) { trace = fmt.Sprintf(f, args...) })
			rows, _, _ := search(t.Context(), "browser gate")
			if (len(rows) > 0) != tc.allow || h.outward && calls != 0 || !h.outward && calls != 1 {
				t.Fatalf("rows=%v calls=%d %s", rows, calls, trace)
			}
			if tc.name == "both-shared" && !strings.Contains(rows[0].Text, "project:beta, project:gamma") {
				t.Fatal(rows)
			}
			if tc.name == "revoke-before-delivery" && !strings.Contains(trace, "verified=1") {
				t.Fatal(trace)
			}
		})
	}
}
