package inboxcontext

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"pgregory.net/rapid"
)

func TestChatNameFallback(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put := func(id, kind string) {
		t.Helper()
		if err := store.PutChat(&kb.Chat{ID: id, Name: "Team", Source: "sample", Kind: kind}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id, kind string) {
		t.Helper()
		put(id, kind)
		old := time.Unix(1, 0)
		if err := os.Chtimes(filepath.Join(store.Dir, kb.KindChat), old, old); err != nil {
			t.Fatal(err)
		}
	}
	check := func(chatID, kind, want string, exact bool) {
		t.Helper()
		got, byID := resolveKBChat(store, ItemSnapshot{chatID: chatID, source: "sample", title: "Team", kind: kind})
		if byID != exact || (got == nil) != (want == "") || got != nil && got.ID != want {
			t.Fatalf("id %q kind %q got %v exact %t, want %q exact %t", chatID, kind, got, byID, want, exact)
		}
	}
	add("a", "group")
	check("missing", "group", "", false)
	check("", "reply", "a", false)
	check("", "group", "a", false)
	add("b", "dm")
	check("", "mention", "a", false)
	check("", "", "", false)
	check("", "dm", "b", false)
	add("c", "")
	check("", "group", "", false)
	check("", "dm", "", false)
	check("", "bot", "c", false)
	check("", "bot", "c", false)
	put("c", "group")
	check("", "bot", "", false)
	check("", "group", "", false)
	check("b", "group", "b", true)
	check("", "dm", "b", false)
	for _, snap := range []ItemSnapshot{{source: "sample"}, {title: "Team"}} {
		if got, exact := resolveKBChat(store, snap); got != nil || exact {
			t.Fatal("ineligible lookup")
		}
	}
}

func TestChatNameIndexMatchesLinearSearch(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		store, err := kb.NewStore(t.TempDir())
		if err != nil {
			rt.Fatal(err)
		}
		kinds := []string{"", "dm", "group", "bot", "mail", "custom", "mention", "reply"}
		pick := func(a, b string) string { return rapid.SampledFrom([]string{a, b}).Draw(rt, "field") }
		rows := map[string]kb.Chat{}
		for range rapid.IntRange(1, 10).Draw(rt, "writes") {
			id := fmt.Sprintf("room-%d", rapid.IntRange(0, 3).Draw(rt, "slot"))
			row := kb.Chat{ID: id, Source: pick("sample", "other"), Name: pick("Team", "team"), Kind: rapid.SampledFrom(kinds).Draw(rt, "kind")}
			rows[id] = row
			if err := store.PutChat(&row); err != nil {
				rt.Fatal(err)
			}
			old := time.Unix(1, 0)
			if err := os.Chtimes(filepath.Join(store.Dir, kb.KindChat), old, old); err != nil {
				rt.Fatal(err)
			}
			for _, kind := range kinds {
				snap := ItemSnapshot{source: "sample", title: "Team", kind: kind}
				var want string
				for _, c := range rows {
					if c.Source == snap.source && c.Name == snap.title && kbChatKindMatches(c.Kind, snap.kind) {
						if want != "" {
							want = ""
							break
						}
						want = c.ID
					}
				}
				got, exact := resolveKBChat(store, snap)
				if exact || (got == nil) != (want == "") || got != nil && got.ID != want {
					rt.Fatalf("kind %q got %v, want %q", kind, got, want)
				}
			}
		}
	})
}
