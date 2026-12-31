package kbtools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
)

func (h *fakeHost) SessionPlaces(ctx context.Context, ext string, params assistantwire.AssistantSessionPlacesParams) (assistantwire.AssistantSessionPlacesResult, error) {
	lookup := func(machine, id string) (*db.LogicalConversation, error) {
		var row db.LogicalConversation
		row.MachineID, row.SessionID = machine, "work"
		if id == "ambiguous" || machine == "a" && (id == "work" || id == "old" || id == "new") {
			return &row, nil
		}
		return nil, nil
	}
	places := func(context.Context, []string) (map[string]string, map[string]string) {
		spaces := map[string]string{"room": "private", "former": "", "plain": "", "guest": "", "meeting": "", "deleted": "", "unbound": ""}
		return spaces, map[string]string{"work": "atlas", "other": "garden", "local": "diary", "closed": "past", "unbound": ""}
	}
	guest := func(_ context.Context, _, id string) bool { return id == "guest" || id == "meeting" }
	deleted := func(_ context.Context, _, id string) bool { return id == "deleted" }
	opts := conversationhistory.NewOptions(false, []string{"a", "b"}, nil, nil, nil).Logical(lookup, nil).
		Ledgers(guest, nil, nil, deleted).Places(places).Read(time.Time{}, time.Time{}, 0, 0, "main")
	return opts.SessionPlaces(ctx, params.IDs)
}

func TestConversationMemorySources(t *testing.T) {
	h := newHost(t)
	for _, slug := range []string{"atlas", "garden", "diary", "past"} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Use blue for delivery."}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, slug := range []string{"diary", "past"} {
		project, ok := h.e.Store.Project(slug)
		if !ok {
			t.Fatal(slug)
		}
		if slug == "diary" {
			project.LocalOnly = true
		} else {
			project.Status = "ignored"
		}
		if err := h.e.Store.PutProject(project); err != nil {
			t.Fatal(err)
		}
	}
	const query = "Which color for warehouse delivery?"
	for _, tc := range []struct {
		name, caller, ref string
		refs              []string
		want              int
	}{
		{"owner", "main", "conversation:main", nil, 1},
		{"owner_former_main", "main", "conversation:former", nil, 1},
		{"owner_unbound_leader", "main", "conversation:unbound", nil, 1},
		{"owner_plain", "main", "conversation:plain", nil, 1},
		{"owner_guest", "main", "conversation:guest", nil, 0},
		{"owner_meeting", "main", "conversation:meeting", nil, 0},
		{"owner_deleted", "main", "conversation:deleted", nil, 0},
		{"leader_former_main", "leader", "conversation:former", nil, 0},
		{"worker_former_main", "worker", "conversation:former", nil, 0},
		{"cross_former_main", "cross", "conversation:former", nil, 0},
		{"leader_plain", "leader", "conversation:plain", nil, 0},
		{"worker_plain", "worker", "conversation:plain", nil, 0},
		{"ordinary_former", "ordinary", "conversation:former", nil, 0},
		{"owner_mixed_local", "main", "conversation:former", []string{"conversation:local"}, 0},
		{"owner_work", "main", "conversation:work", nil, 1},
		{"owner_mixed", "main", "conversation:main", []string{"conversation:other"}, 1},
		{"owner_unknown", "main", "conversation:unknown", nil, 0},
		{"owner_ambiguous", "main", "conversation:ambiguous", nil, 0},
		{"owner_space", "main", "conversation:room", nil, 0},
		{"owner_local", "main", "conversation:local", nil, 0},
		{"owner_closed", "main", "conversation:closed", nil, 0},
		{"ordinary_work", "ordinary", "conversation:work", nil, 0},
		{"cross_enabled", "cross", "conversation:other", nil, 1},
		{"cross_disabled", "worker", "conversation:other", nil, 0},
		{"cross_local", "cross", "conversation:local", nil, 0},
		{"cross_closed", "cross", "conversation:closed", nil, 0},
		{"cross_main", "cross", "conversation:main", nil, 0},
		{"cross_mixed", "cross", "conversation:other", []string{"conversation:local"}, 0},
		{"leader", "leader", "conversation:work", nil, 1},
		{"leader_other", "leader", "conversation:other", nil, 0},
		{"leader_mixed", "leader", "conversation:work", []string{"conversation:main"}, 0},
		{"ordinary", "ordinary", "conversation:main", nil, 0},
		{"worker", "worker", "conversation:work", nil, 1},
		{"segments", "worker", "conversation:old", []string{"conversation:new", "project:atlas"}, 1},
		{"worker_mixed", "worker", "conversation:work", []string{"conversation:other"}, 0},
		{"main_denied", "worker", "conversation:main", nil, 0},
		{"unknown", "worker", "conversation:unknown", nil, 0},
		{"ambiguous", "worker", "conversation:ambiguous", nil, 0},
		{"space", "worker", "conversation:room", nil, 0},
		{"outward", "outward", "conversation:work", nil, 0},
		{"published", "worker", "project:atlas", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.outward = tc.caller == "outward"
			ctx := WithMemoryPersonal(t.Context(), true)
			if tc.caller == "main" {
				ctx = WithOwnerMain(ctx, func(context.Context) string { return "" })
			}
			if tc.caller == "leader" {
				ctx = WithMemoryProject(ctx, "atlas")
			}
			c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
				if tc.caller == "main" && p.CallerScene != wire.MemoryCallerSceneOwnerMain || tc.caller == "ordinary" && p.CallerScene == wire.MemoryCallerSceneOwnerMain || tc.caller == "leader" && p.CallerScene != wire.MemoryCallerSceneOwnerLeader {
					t.Errorf("unexpected scene %q", p.CallerScene)
				}
				row := wire.MemoryEntry{ID: "item", Text: "Use blue for delivery.", Status: "active", Layer: "fact", SourceRef: tc.ref, SourceRefs: tc.refs}
				return []wire.MemoryEntriesResult{{Tagged: true, AllSharedProjects: p.AllSharedProjects, Entries: []wire.MemoryEntry{row}}}
			}), WithSessionPlaces(h.SessionPlaces), WithWorkerCrossProjectSearch(func(context.Context) bool { return tc.caller == "cross" }))
			var got int
			if tc.caller == "worker" || tc.caller == "outward" || tc.caller == "cross" {
				search := c.WorkerSearch(func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)
				rows, _, _ := search(ctx, query)
				got = len(rows)
				opening, recheck := c.PrepareTaskHandoff(ctx, BeginWorkerHandoff(), nil, query, "", "atlas", "en", func(context.Context) bool { return true })
				wantOpening := tc.want
				if tc.caller == "cross" {
					wantOpening = 0
					if got > 0 && !strings.HasPrefix(rows[0].Text, "[project:garden]") {
						t.Errorf("unexpected attribution %q", rows[0].Text)
					}
				}
				if len(opening) != wantOpening || wantOpening == 1 && (recheck == nil || !recheck(ctx)) {
					t.Errorf("opening delivered %d, want %d with current grant", len(opening), wantOpening)
				}
			} else {
				for _, entry := range c.MainFacts(ctx, query) {
					if entry.Assistant("").Text == "Use blue for delivery." {
						got++
					}
				}
			}
			if got != tc.want {
				t.Fatalf("delivered %d, want %d", got, tc.want)
			}
		})
	}
}

type movingConversationHost struct {
	*fakeHost
	moved bool
}

func (h *movingConversationHost) SessionPlaces(ctx context.Context, ext string, params assistantwire.AssistantSessionPlacesParams) (assistantwire.AssistantSessionPlacesResult, error) {
	result, err := h.fakeHost.SessionPlaces(ctx, ext, params)
	if h.moved && len(result.Items) > 0 {
		result.Items[0].Project = "garden"
	}
	return result, err
}

func TestConversationHandoffRechecksProject(t *testing.T) {
	h := &movingConversationHost{fakeHost: newHost(t)}
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{Update: kb.Update{Summary: "Warehouse"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		row := wire.MemoryEntry{ID: "item", Text: "Use blue for delivery.", Status: "active", Layer: "fact", SourceRef: "conversation:work"}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{row}}}
	}), WithSessionPlaces(h.SessionPlaces))
	rows, check := c.PrepareTaskHandoff(t.Context(), BeginWorkerHandoff(), nil, "warehouse delivery", "", "atlas", "en", func(context.Context) bool { return true })
	if len(rows) != 1 || check == nil || !check(t.Context()) {
		t.Fatal("missing authorized opening")
	}
	h.outward = true
	if check(t.Context()) {
		t.Fatal("delivered after task became outward")
	}
	h.outward = false
	h.moved = true
	if check(t.Context()) {
		t.Fatal("delivered after the conversation changed projects")
	}
}

type batchConversationHost struct {
	*fakeHost
	sizes []int
}

func (h *batchConversationHost) SessionPlaces(ctx context.Context, ext string, p assistantwire.AssistantSessionPlacesParams) (assistantwire.AssistantSessionPlacesResult, error) {
	h.sizes = append(h.sizes, len(p.IDs))
	return h.fakeHost.SessionPlaces(ctx, ext, p)
}

func TestConversationSourceBatch(t *testing.T) {
	h := &batchConversationHost{fakeHost: newHost(t)}
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{Update: kb.Update{Summary: "Warehouse"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		var rows []wire.MemoryEntry
		for i := range 10 {
			rows = append(rows, wire.MemoryEntry{ID: fmt.Sprint(i), Text: fmt.Sprintf("Use blue for delivery %d.", i), Status: "active", Layer: "fact", SourceRef: "conversation:work", SourceRefs: []string{"conversation:old", "conversation:new"}})
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}
	}), WithSessionPlaces(h.SessionPlaces))
	search := c.WorkerSearch(func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)
	rows, _, _ := search(t.Context(), "warehouse delivery")
	if len(rows) != 10 || len(h.sizes) != 1 || h.sizes[0] != 30 {
		t.Fatalf("deliveries=%d lookup sizes=%v", len(rows), h.sizes)
	}
}

func TestConversationProviderIsolation(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{Update: kb.Update{Summary: "Warehouse"}}); err != nil {
		t.Fatal(err)
	}
	// Both providers cite the same conversation. Only one can resolve it.
	var reads factRead
	for _, ext := range []string{"allowed", "denied"} {
		row := wire.MemoryEntry{ID: ext, Text: ext + " delivery", Status: "active", Layer: "fact", SourceRef: "conversation:work"}
		reads = append(reads, extmgr.MemorySourceRead{Extension: ext, SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{row}}}})
	}
	calls := map[string]int{}
	lookup := func(ctx context.Context, ext string, p assistantwire.AssistantSessionPlacesParams) (assistantwire.AssistantSessionPlacesResult, error) {
		calls[ext]++
		if len(p.IDs) != 1 || p.IDs[0] != "work" {
			t.Errorf("provider=%q ids=%v", ext, p.IDs)
		}
		if ext != "allowed" {
			return assistantwire.AssistantSessionPlacesResult{}, nil
		}
		return h.SessionPlaces(ctx, ext, p)
	}
	c := NewWithSync(h, reads, WithSessionPlaces(lookup))
	search := c.WorkerSearch(func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)
	rows, status, _ := search(t.Context(), "warehouse delivery")
	if calls["allowed"] != 1 || calls["denied"] != 1 || len(calls) != 2 || status != "ok" || len(rows) != 1 || rows[0].Text != "allowed delivery" {
		t.Fatalf("calls=%v status=%s rows=%+v", calls, status, rows)
	}
}
