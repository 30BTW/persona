package kbtools

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
)

type searchConversationCase struct {
	role, ref string
	others    []string
	scene     wire.MemoryCallerScene
	want      int
}

func (tc searchConversationCase) check(t *testing.T) {
	t.Helper()
	h := newHost(t)
	for _, slug := range []string{"atlas", "garden"} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{}); err != nil {
			t.Fatal(err)
		}
	}
	h.retireFacts = NewCallerFacts("session", tc.role == "main", tc.role == "leader", "")
	caller := kbrel.Caller{Known: true}
	ctx := WithMemoryPersonal(t.Context(), true)
	kind, messages := "", true
	switch tc.role {
	case "leader":
		ctx = WithMemoryProject(ctx, "atlas")
	case "worker":
		ctx = requestrole.WithNotOwner(ctx, true)
	case "space":
		caller.Space = "shared"
	case "guest":
		caller.Guest = true
		ctx = WithGuestMemory(ctx, "guest")
	case "room":
		h.retireFacts = NewCallerFacts("session", true, false, "")
		ctx = meetingtools.WithRoomScope(ctx)
	case "kind", "no-messages":
		h.retireFacts = NewCallerFacts("session", true, false, "")
		if tc.role == "kind" {
			kind = kb.KindChat
		} else {
			messages = false
		}
	}
	ctx = kbrel.WithCaller(ctx, caller)
	calls := 0
	reader := semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
		calls++
		if p.CallerScene != tc.scene || tc.scene != "" && !private {
			t.Errorf("scene %q, private %v, want %q", p.CallerScene, private, tc.scene)
		}
		if tc.role == "leader" && (len(p.Projects) != 1 || p.Projects[0] != "atlas") {
			t.Errorf("projects = %v", p.Projects)
		}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{
			ID: "item", Text: "Use blue for delivery.", Status: "active", Layer: "fact", SourceRef: tc.ref, SourceRefs: tc.others,
		}}}}
	})
	c := NewWithSync(h, reader, WithCallerAuthority(h), WithSessionPlaces(h.SessionPlaces))
	args, err := json.Marshal(map[string]any{"query": "Which color for warehouse delivery?", "kind": kind, "messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Tool(ctx, "kb_search", args)
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := 1
	if tc.role == "room" {
		wantCalls = 0
	}
	if rows := semanticResults(t, out); calls != wantCalls || len(rows) != tc.want {
		t.Fatalf("%s %s: reads %d, matches %d, want %d and %d", tc.role, tc.ref, calls, len(rows), wantCalls, tc.want)
	}
}

func TestKBSearchConversationOwnerMain(t *testing.T) {
	for _, ref := range []string{"conversation:main", "conversation:work", "conversation:other"} {
		searchConversationCase{role: "main", ref: ref, scene: wire.MemoryCallerSceneOwnerMain, want: 1}.check(t)
	}
}

func TestKBSearchFormerMain(t *testing.T) {
	searchConversationCase{role: "main", ref: "conversation:former", scene: wire.MemoryCallerSceneOwnerMain, want: 1}.check(t)
	searchConversationCase{role: "leader", ref: "conversation:former", scene: wire.MemoryCallerSceneOwnerLeader}.check(t)
}

func TestKBSearchOwnerSourceBoundaries(t *testing.T) {
	for _, id := range []string{"guest", "meeting", "deleted", "room", "unknown", "ambiguous", "local", "closed"} {
		t.Run(id, func(t *testing.T) {
			searchConversationCase{role: "main", ref: "conversation:" + id, scene: wire.MemoryCallerSceneOwnerMain}.check(t)
		})
	}
}

func TestKBSearchConversationBoundLeader(t *testing.T) {
	searchConversationCase{role: "leader", ref: "conversation:old", scene: wire.MemoryCallerSceneOwnerLeader, want: 1}.check(t)
}

func TestKBSearchConversationSourcePermissions(t *testing.T) {
	for _, ref := range []string{"main", "other", "unknown", "ambiguous", "room"} {
		searchConversationCase{role: "leader", ref: "conversation:" + ref, scene: wire.MemoryCallerSceneOwnerLeader}.check(t)
	}
}

func TestKBSearchConversationMixedSources(t *testing.T) {
	tc := searchConversationCase{role: "leader", ref: "conversation:work", others: []string{"conversation:new"}, scene: wire.MemoryCallerSceneOwnerLeader, want: 1}
	tc.check(t)
	tc.others = append(tc.others, "conversation:other")
	tc.want = 0
	tc.check(t)
}

func TestKBSearchConversationCallerIsolation(t *testing.T) {
	for _, role := range []string{"ordinary", "worker", "guest", "room", "space", "kind", "no-messages"} {
		searchConversationCase{role: role, ref: "conversation:main"}.check(t)
	}
	searchConversationCase{role: "main", ref: "conversation:main", scene: wire.MemoryCallerSceneOwnerMain, want: 1}.check(t)
}
