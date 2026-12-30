package ledger

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// An extension-created mute is deleted by the visible-rule route only when the boundary shows it; the owner route and
// the repository route keep the full keep set together.
func TestVisibleRuleRemovalChecksAndKeepsTogether(t *testing.T) {
	ctx := context.Background()
	cfg := &assistantwire.InboxVisibilityConfig{DirectChats: true, Sources: []string{"lark"}}
	denied := map[string]bool{"lark": false}

	b, _, _ := loaded(t)
	b.mu.Lock()
	b.mutes = []InboxMute{
		{ID: "hidden", Source: "lark", Tag: "repo", Value: "r1", Name: "r1", CreatedByExtension: "ext"},
	}
	b.mu.Unlock()

	if err := b.RemoveVisibleMute(ctx, "hidden", cfg, denied, true); err != nil {
		t.Fatal(err)
	}
	if got := b.ListedMutes(); len(got) != 1 || got[0].ID != "hidden" {
		t.Fatalf("a hidden extension rule was removed: %+v", got)
	}
	if err := b.RemoveVisibleMute(ctx, "hidden", cfg, denied, false); err != nil {
		t.Fatal(err)
	}
	if got := b.ListedMutes(); len(got) != 0 {
		t.Fatalf("the owner route must remove the rule: %+v", got)
	}

	b.mu.Lock()
	b.mutes = []InboxMute{
		{ID: "keep-a", Source: "github", Tag: "repo", Value: "a", Name: "a"},
		{ID: "drop-b", Source: "github", Tag: "repo", Value: "b", Name: "b"},
	}
	b.mu.Unlock()
	if err := b.RemoveRepoMutes(ctx, "github", "repo", map[string]bool{"a": true}); err != nil {
		t.Fatal(err)
	}
	got := b.ListedMutes()
	if len(got) != 1 || got[0].Value != "a" {
		t.Fatalf("keep set must retain a and drop b, got %+v", got)
	}
}
