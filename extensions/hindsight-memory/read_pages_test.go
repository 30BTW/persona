package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

const hostAnswerMost = 128 << 10

// readLikeHost follows the cursors as the host does and returns every page.
func readLikeHost(t *testing.T, e *engine, env entriesEnvelope) []entriesAnswer {
	t.Helper()
	var pages []entriesAnswer
	for {
		page, err := e.answerEntries(t.Context(), env)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > hostAnswerMost || len(page.After) > 512 {
			t.Fatalf("page %d: %d bytes, cursor %d bytes", len(pages), len(raw), len(page.After))
		}
		pages = append(pages, page)
		if !page.HasMore {
			return pages
		}
		env.After = page.After
	}
}

func recallCount(f *fakeHindsight) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.recallBodies)
}

func TestEntriesReadRecallsOnce(t *testing.T) {
	for _, tc := range []struct {
		name       string
		docs, text int
		pages      int
	}{
		{"short facts fit one page", 90, 60, 1},
		{"long facts are split by bytes", 90, 3600, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, e := newFake(t)
			var docs []seedReadDoc
			for i := range tc.docs {
				docs = append(docs, seedReadDoc{project: fmt.Sprintf("project-%d", i%3), text: fmt.Sprintf("GATE-%02d %s", i, strings.Repeat("x", tc.text))})
			}
			seedReadDocs(t, f, e, docs)
			env := entriesV2Params("", nil, "gate")
			env.Scope, env.Visibility, env.AllSharedProjects, env.Limit = "worker", "shared", true, 200
			before := recallCount(f)
			pages := readLikeHost(t, e, env)
			var got []wire.MemoryEntry
			for _, page := range pages {
				got = append(got, page.Entries...)
			}
			if n := recallCount(f) - before; n != 1 || len(pages) != tc.pages {
				t.Errorf("recalls=%d pages=%d, want 1 and %d", n, len(pages), tc.pages)
			}
			if len(got) != tc.docs {
				t.Fatalf("entries=%d want %d", len(got), tc.docs)
			}
			for i, entry := range got {
				if !strings.HasPrefix(entry.Text, fmt.Sprintf("GATE-%02d ", i)) || entry.Rank != 1000-i {
					t.Fatalf("entry %d: rank %d %.10q", i, entry.Rank, entry.Text)
				}
			}
			if n := len(e.recalls.held); n != 0 {
				t.Errorf("%d answers still held after the last page", n)
			}
		})
	}
}

// A held answer belongs to one cursor. It must not reach another request, nor
// outlive the grant of any record in it.
func TestHeldRecallStaysWithItsRead(t *testing.T) {
	setup := func(t *testing.T) (*engine, entriesEnvelope) {
		f, e := newFake(t)
		seedReadDocs(t, f, e, []seedReadDoc{{project: "atlas", text: "Gate one"}, {project: "beta", text: "Gate two"}, {project: "gamma", text: "Gate three"}})
		env := entriesV2Params("", nil, "gate")
		env.Scope, env.Visibility, env.AllSharedProjects, env.Limit = "worker", "shared", true, 1
		page, err := e.answerEntries(t.Context(), env)
		if err != nil || !page.HasMore || len(e.recalls.held) != 1 {
			t.Fatal(page, err)
		}
		env.After = page.After
		return e, env
	}
	for name, change := range map[string]func(*testing.T, *engine, *entriesEnvelope){
		"other query":   func(_ *testing.T, _ *engine, p *entriesEnvelope) { p.Query = "another gate" },
		"without grant": func(_ *testing.T, _ *engine, p *entriesEnvelope) { p.AllSharedProjects = false },
		"one project": func(_ *testing.T, _ *engine, p *entriesEnvelope) {
			p.AllSharedProjects, p.Projects = false, []string{"atlas"}
		},
		"owner": func(_ *testing.T, _ *engine, p *entriesEnvelope) {
			p.AllSharedProjects, p.Scope, p.Visibility = false, "owner", "private"
		},
		"unshared record": func(t *testing.T, e *engine, _ *entriesEnvelope) {
			b, err := e.bankFor(fixturePartition("default"))
			if err != nil {
				t.Fatal(err)
			}
			if err := b.acquire(t.Context()); err != nil {
				t.Fatal(err)
			}
			defer b.close()
			for id, d := range b.state.Documents {
				if d.projectID() == "gamma" {
					d.Visibility = "private"
					b.state.Documents[id] = d
				}
			}
			if err := b.save(); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, env := setup(t)
			change(t, e, &env)
			if page, err := e.answerEntries(t.Context(), env); err == nil {
				t.Fatalf("cursor accepted: %+v", page)
			}
		})
	}
	t.Run("two equal requests", func(t *testing.T) {
		e, env := setup(t)
		again := env
		again.After = ""
		page, err := e.answerEntries(t.Context(), again)
		if err != nil || page.After == env.After || len(e.recalls.held) != 2 {
			t.Fatal("two reads shared one held answer", page.After, err)
		}
	})
	t.Run("bounded", func(t *testing.T) {
		h := &heldRecalls{}
		first := h.hold(recallResponse{})
		for range heldRecallMost {
			h.hold(recallResponse{})
		}
		if len(h.held) != heldRecallMost || h.get(first) != nil {
			t.Fatal("held answers are not bounded")
		}
	})
}
