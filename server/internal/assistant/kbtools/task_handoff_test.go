package kbtools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestTaskHandoffPolicyMentionsAndRetirement(t *testing.T) {
	h := newHost(t)
	s := h.e.Store
	s.RecordSourceEvents = func() bool { return true }
	if err := s.PutProject(&kb.Project{Slug: "orchard", Name: "Orchard", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	in := kb.NewAcceptedProjectMemoryInput("plan", "", time.Now(), "Done", nil, nil)
	in.AddDecision("Water supply", "Use drip lines", "Reduce waste")
	in.AddDecision("Water storage", "Keep the reservoir", "Reserve capacity")
	if err := h.e.SettleAcceptedProjectMemory("orchard", in); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishAcceptedDecisions("orchard", in); err != nil {
		t.Fatal(err)
	}
	d, _ := h.e.ProjectMemoryForDispatch("orchard", 0, 2, 0)
	if len(d.Decisions) != 2 {
		t.Fatal("missing decisions")
	}
	const title = "Water planning"
	c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		if p.Query != title || private || len(p.Projects) != 1 || p.Projects[0] != "orchard" {
			t.Fatal("unexpected outbound query or scope")
		}
		var entries []wire.MemoryEntry
		for i, r := range d.Decisions {
			entries = append(entries, wire.MemoryEntry{ID: fmt.Sprint(i), Layer: "fact", Status: "active", UpdatedAt: r.RecordedAt, Text: r.Question + " " + r.Decision + " " + r.Reason, SourceRef: "project:orchard", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "orchard"}}}})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}}
	}))
	ctx := t.Context()
	allow := true
	authorize := func(context.Context) bool { return allow }
	trace := BeginWorkerHandoff()
	rows, check := c.PrepareTaskHandoff(ctx, trace, nil, title, "", "orchard", "en", authorize)
	if len(rows) != 2 || check == nil || !check(ctx) {
		t.Fatal("missing opening", trace.outcome)
	}
	if _, err := h.e.RetireProjectMemory("orchard", d.Decisions[0].ID, "obsolete", kb.ProjectMemoryOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if check(ctx) {
		t.Fatal("retired dispatch survived")
	}
	trace = BeginWorkerHandoff()
	rows, check = c.PrepareTaskHandoff(ctx, trace, nil, title, "", "orchard", "en", authorize)
	if len(rows) != 1 || !strings.Contains(rows[0].Text, d.Decisions[1].Decision) || check == nil || !check(ctx) {
		t.Fatal("expected only current evidence")
	}
	allow = false
	if check(ctx) {
		t.Fatal("revoked grant")
	}
	trace.Log("sample", func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		if !strings.Contains(line, "outcome=prepared merged=2 project_denied=1 verified=1 selected=1 elapsed=") ||
			strings.Contains(line, "Water") || strings.Contains(line, "reservoir") || strings.Contains(line, "orchard") {
			t.Fatal("unexpected diagnostics")
		}
	})
}

func TestTaskHandoffUsesBriefAndTitle(t *testing.T) {
	const title = "Water planning"
	const goal = "Inspect reservoir capacity"
	calls := 0
	c := NewWithSync(newHost(t), semanticReadFunc(func(p wire.MemoryEntriesParams, _ bool) []wire.MemoryEntriesResult {
		calls++
		if p.Query != goal+"\n"+title {
			t.Fatal("unexpected query")
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "one", Text: "Water reservoir capacity", Layer: "fact", SourceRef: "external:notes.md", Status: "active"}}}}
	}))
	trace := BeginWorkerHandoff()
	ctx, cancel := context.WithTimeout(t.Context(), memoryapp.HandoffReadTimeout)
	defer cancel()
	rows, check := c.PrepareTaskHandoff(ctx, trace, nil, title, goal, "", "en", func(context.Context) bool { return true })
	if ctx.Err() != nil || len(rows) != 1 || check == nil || calls != 1 {
		t.Fatal("bounded read failed", trace.outcome)
	}
}

func TestTaskHandoffReportsTimeoutAndDenial(t *testing.T) {
	h := newHost(t)
	c := NewWithSync(h, delayedFacts{delay: 3 * time.Second})
	for _, tc := range []struct {
		query, want string
		outward     bool
	}{{"  ", "query_denied", false}, {"Water planning", "outward_reader", true}} {
		h.outward = tc.outward
		trace := BeginWorkerHandoff()
		rows, check := c.prepareHandoff(t.Context(), tc.query, "", "en", func(context.Context) bool {
			t.Fatal("authorization should not run")
			return false
		}, trace)
		if len(rows) != 0 || check != nil || trace.outcome != tc.want {
			t.Error(trace.outcome)
		}
	}
	h.outward = false
	for _, allowed := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		trace := BeginWorkerHandoff()
		rows, check := c.PrepareTaskHandoff(ctx, trace, nil, "Water planning", "", "", "en", func(context.Context) bool { return allowed })
		cancel()
		if len(rows) != 0 || check != nil || allowed && trace.outcome != "timeout" || !allowed && trace.outcome != "todo_denied" {
			t.Error(trace.outcome)
		}
	}
}

func TestTaskHandoffQuery(t *testing.T) {
	const title = "Check levels"
	for _, tc := range []struct{ title, goal, want string }{
		{title, "", title}, {title, title, title},
		{title, "Inspect the old reservoir", "Inspect the old reservoir\n" + title},
		// Wording never decides whether a task may look up shared facts.
		{"Rotate the API key", "The engine reads 500 tokens", "The engine reads 500 tokens\nRotate the API key"},
		{"", "Inspect the reservoir", ""}, {"two\nlines", "", ""}, {title, "> quoted", ""}, {title, "a\x00b", ""}, {title, "\xff", ""},
	} {
		if got, _ := taskHandoffQuery(tc.title, tc.goal); got != tc.want {
			t.Errorf("title %q goal %q: got %q", tc.title, tc.goal, got)
		}
	}
}
