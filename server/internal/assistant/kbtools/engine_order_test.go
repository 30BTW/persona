package kbtools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/proto"
)

func enginePage(texts ...string) semanticReadFunc {
	return func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		page := wire.MemoryEntriesResult{Tagged: true}
		for i, text := range texts {
			page.Entries = append(page.Entries, wire.MemoryEntry{ID: string(rune('a' + i)), Text: text, SourceRef: "external:notes.md", Layer: "fact", Status: "active", Rank: 1000 - i})
		}
		return []wire.MemoryEntriesResult{page}
	}
}

func TestMainFactsTrustsTheEngine(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule notes are blocked.", Log: "Orchard irrigation schedule had no result."}}); err != nil {
		t.Fatal(err)
	}
	decision := kb.ProjectMemoryRecord{Type: kb.ProjectMemoryDecision, ID: "choice", Question: "Orchard irrigation schedule?", Decision: "Thursday", Verification: kb.ProjectMemoryAccepted}
	if err := h.e.AppendProjectMemory("orchard", decision); err != nil {
		t.Fatal(err)
	}
	const query = "orchard irrigation schedule"
	read := func(r memorySearchReader) string {
		var texts []string
		for _, e := range NewWithSync(h, r).MainFacts(WithMemoryPersonal(t.Context(), true), query) {
			texts = append(texts, e.Assistant("").Text)
		}
		return strings.Join(texts, "|")
	}
	// None of these share a word with the question. Wording never drops one.
	got := read(enginePage("Turn the red lever.", "The engine reads only the first 500 tokens.", "The shed access token is example.", "Rowan has the keys.", "It takes two people."))
	want := []string{"Turn the red lever.", "The engine reads only the first 500 tokens.", "The shed access token is example.", "Rowan has the keys.", "It takes two people."}
	at := -1
	for _, text := range want {
		next := strings.Index(got, text)
		if next <= at {
			t.Fatalf("%q missing or out of order in %q", text, got)
		}
		at = next
	}
	for name, r := range map[string]memorySearchReader{"results": enginePage("Turn the red lever."), "empty": enginePage()} {
		if got := read(r); strings.Contains(got, "blocked") || strings.Contains(got, "no result") || strings.Contains(got, "Thursday") {
			t.Errorf("engine %s: %q", name, got)
		}
	}
	var many []string
	for i := range 20 {
		many = append(many, "Row "+strings.Repeat("x", i+1)+".")
	}
	if got := strings.Split(read(enginePage(many...)), "|"); len(got) != len(many) {
		t.Errorf("kept %d of %d engine results", len(got), len(many))
	}
	if got := read(factRead{{Err: errors.New("offline")}}); !strings.Contains(got, "blocked") {
		t.Errorf("no local fallback while the engine is down: %q", got)
	}
}

func TestOwnerRecallCurrentWordsAndOrder(t *testing.T) {
	h := newHost(t)
	ctx := WithMemoryPersonal(t.Context(), true)
	for _, q := range []string{"好的", "进展呢", "有结果吗？", "那这个呢", "登录 cookie 和密码怎么改？", "上周 token 消耗如何？", "token usage", "show the access token", strings.Repeat("orchard ", 257) + "status", "Read-only monitoring errors=0, no automatic rollback", "a < b"} { // i18n-ignore: user query fixtures
		t.Run(q, func(t *testing.T) {
			calls := 0
			c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, personal bool) []wire.MemoryEntriesResult {
				calls++
				if !personal || p.Query != q {
					t.Error("changed owner query")
				}
				return enginePage("Zulu", "Alpha", "Foxtrot")(p, personal)
			}))
			got := c.MainFacts(ctx, q)
			section, sent := memoryapp.MainFacts(got, "en", memrecall.NewTurnDedup(), strings.ToLower)
			if calls != 1 || len(sent) != 3 || strings.Index(section, "Zulu") < 0 || strings.Index(section, "Zulu") >= strings.Index(section, "Alpha") || strings.Index(section, "Alpha") >= strings.Index(section, "Foxtrot") {
				t.Fatalf("calls=%d sent=%v", calls, sent)
			}
		})
	}
}

func TestOwnerRecallSourceOnly(t *testing.T) {
	const q = "Post-deploy health check abc1234 errors=0"
	for _, kind := range []string{proto.SourceSupervision, proto.SourceNotice, proto.SourcePatrol, proto.SourceScheduledTask, proto.SourceMeeting} {
		if AutoInjectQuery(q, kind, t.Logf) != "" {
			t.Fatal(kind)
		}
	}
	if AutoInjectQuery(q, "", t.Logf) != q || AutoInjectQuery(q, proto.SourceConversation, t.Logf) != q {
		t.Fatal("owner text was classified as a system message")
	}
}

func TestOwnerRecallRejectsGuestAndRoom(t *testing.T) {
	owner := WithMemoryPersonal(t.Context(), true)
	for name, ctx := range map[string]context.Context{"guest": kbrel.WithCaller(owner, kbrel.Caller{Known: true, Guest: true}), "room": meetingtools.WithRoomScope(owner), "space": kbrel.WithCaller(owner, kbrel.Caller{Known: true, Space: "room"}), "unknown": kbrel.WithCaller(owner, kbrel.Caller{}), "guestSession": WithGuestMemory(owner, "example")} {
		t.Run(name, func(t *testing.T) {
			r := &queryRecordingReader{}
			if rows := NewWithSync(newHost(t), r).MainFacts(ctx, "hello"); len(rows) != 0 || len(r.queries) != 0 {
				t.Fatal("unauthorized read")
			}
		})
	}
}

func TestOwnerRecallRechecksProjectDuringRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		local  bool
		status string
		want   int
	}{{"unrelated write", false, "active", 2}, {"personal", true, "active", 1}, {"archived", false, "merged", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			p := &kb.Project{Slug: "orchard", Name: "Orchard", Status: "active"}
			if err := h.e.Store.PutProject(p); err != nil {
				t.Fatal(err)
			}
			if err := h.e.Store.PutSummary(kb.KindProject, p.Slug, "Browser gate for orchard"); err != nil {
				t.Fatal(err)
			}
			ctx := WithMemoryPersonal(t.Context(), true)
			c := NewWithSync(h, semanticReadFunc(func(params wire.MemoryEntriesParams, personal bool) []wire.MemoryEntriesResult {
				p.LocalOnly, p.Status = tc.local, tc.status
				if err := h.e.Store.PutProject(p); err != nil {
					t.Error(err)
				}
				page := enginePage("Still visible")(params, personal)
				page[0].Entries = append(page[0].Entries, projectHit("orchard"))
				return page
			}))
			rows := c.MainFacts(ctx, "hello")
			if len(rows) != tc.want || rows[0].Assistant("").Text != "Still visible" {
				t.Fatalf("got %d facts", len(rows))
			}
			if tc.want == 1 {
				r := &queryRecordingReader{}
				NewWithSync(h, r).MainFacts(WithMemoryProject(ctx, p.Slug), "hello")
				if len(r.queries) > 0 {
					t.Error("queried a private or archived project")
				}
			}
		})
	}
}

func TestOwnerRecallArchiveExclusion(t *testing.T) {
	h := newHost(t)
	_, ref := archiveSemanticChat(t, h)
	c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, personal bool) []wire.MemoryEntriesResult {
		h.e.ArchiveFence = func() []kb.ArchiveExclusion { return []kb.ArchiveExclusion{kb.ExcludeArchive("", nil)} }
		page := enginePage("Archived", "Visible")(p, personal)
		page[0].Entries[0].SourceRef = ref
		return page
	}))
	rows := c.MainFacts(WithMemoryPersonal(t.Context(), true), "hello")
	if len(rows) != 1 || rows[0].Assistant("").Text != "Visible" {
		t.Fatal("archive exclusion ignored")
	}
}
