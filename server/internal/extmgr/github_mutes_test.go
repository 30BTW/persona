//go:build !persona_without_github && !persona_core_only

package extmgr

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/githubwire"
)

// GitHub's muted repositories are the inbox's (the manager's) mutes: the ones its options kept move there when the
// manager connects; its settings list them from there and set them there; a repository without its owner is refused.
func TestGitHubMutedReposAreTheInboxMutes(t *testing.T) {
	h := newTestManager(t)
	h.store = newKeepStore()
	h.connectors = connector.NewRegistry(nil)
	ctx := context.Background()
	gh := newGitHubForTest(t, []string{"Example-Org/Old-Site"})
	if err := h.addConnector(gh); err != nil {
		t.Fatal(err)
	}
	fm, link := connectFakeManager(t, h)
	eventually(t, 5*time.Second, "the old ones moved", func() bool {
		fm.mu.Lock()
		defer fm.mu.Unlock()
		return slices.Equal(fm.repos["github"], []string{"Example-Org/Old-Site"})
	})
	eventually(t, 5*time.Second, "GitHub's options emptied", func() bool {
		var kept struct {
			MutedRepos []string `json:"muted_repos"`
		}
		_ = json.Unmarshal(gh.Options(), &kept)
		return len(kept.MutedRepos) == 0
	})
	listed := func() []string {
		for _, info := range h.listedConnectors(ctx, true) {
			if info.ID == "github" {
				var o struct {
					MutedRepos []string `json:"muted_repos"`
				}
				_ = json.Unmarshal(info.Options, &o)
				return o.MutedRepos
			}
		}
		return nil
	}
	if got := listed(); !slices.Equal(got, []string{"Example-Org/Old-Site"}) {
		t.Fatalf("GitHub's page lists %v", got)
	}
	if err := h.setConnectorOptions(ctx, "github", json.RawMessage(`{"ci":"all","muted_repos":["example-org/new"],"ignore_branches":["train/*"]}`)); err != nil {
		t.Fatal(err)
	}
	if got := listed(); !slices.Equal(got, []string{"example-org/new"}) {
		t.Fatalf("after setting: %v", got)
	}
	var o struct {
		CI string `json:"ci"`
	}
	_ = json.Unmarshal(gh.Options(), &o)
	if o.CI != "all" {
		t.Fatalf("the CI choice did not reach GitHub: %s", gh.Options())
	}
	if err := h.setConnectorOptions(ctx, "github", json.RawMessage(`{"muted_repos":["nope"]}`)); err == nil {
		t.Fatal("a repository without its owner was taken")
	}
	// Options that do not list them (no muted_repos, or null) leave the mutes as they are.
	for _, opts := range []string{`{"ci":"off"}`, `{"ci":"off","muted_repos":null}`} {
		if err := h.setConnectorOptions(ctx, "github", json.RawMessage(opts)); err != nil {
			t.Fatal(err)
		}
		if got := listed(); !slices.Equal(got, []string{"example-org/new"}) {
			t.Fatalf("after saving %s: %v", opts, got)
		}
	}
	// The manager away: GitHub lists no options (the apps draw no inbox section for it): showing none muted would be
	// untrue, and saving that would unmute every repository.
	link.drop()
	for _, info := range h.listedConnectors(ctx, true) {
		if info.ID == "github" && info.Options != nil {
			t.Fatalf("GitHub's options without the manager: %s", info.Options)
		}
	}
}

// newGitHubForTest is the GitHub connector with repositories its options still mute (as before they moved).
func newGitHubForTest(t *testing.T, muted []string) *proc.Conn {
	t.Helper()
	c := signedInGitHub(t)
	raw, _ := json.Marshal(githubwire.InboxOptions{MutedRepos: muted})
	if err := c.SetOptions(raw); err != nil {
		t.Fatal(err)
	}
	return c
}
