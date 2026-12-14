package github

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/modules/github/githubtest"
)

func TestChangesArchiveAThreadOnce(t *testing.T) {
	api, requests := githubtest.ArchiveServer(t, fixtureDay)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}, APIRoot: api}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.check(t.Context())
	batches, next, more, err := c.Changes(context.Background(), "", 20)
	if err != nil || more || len(batches) != 1 {
		t.Fatalf("%d batches, more %v, %v", len(batches), more, err)
	}
	b := batches[0]
	if b.Chat.ID != "example-org-example-repo-12" || b.Chat.Kind != "pr" || b.Chat.Name != "example-repo#12 Add the example" {
		t.Fatalf("chat %+v", b.Chat)
	}
	var lines []string
	for _, m := range b.Messages {
		lines = append(lines, m.SenderName+"|"+m.Text)
	}
	want := []string{"alice|【Add the example】\n示例描述", "bob|请看一下", "bob|（src/example.go:42）这里要判空", "ci-bot[bot] (bot)|Preview ready.", "me|（review）批准了"}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("messages\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if !b.Messages[len(b.Messages)-1].Mine {
		t.Error("my review is not mine")
	}
	if q := requests()[1]; !strings.Contains(q, "involves%3A%40me+updated%3A%3E%3D") || !strings.Contains(q, "order=asc") {
		t.Errorf("search %s", q)
	}
	var cur archiveCursor
	_ = json.Unmarshal([]byte(next), &cur)
	if !cur.Since.Equal(fixtureDay.Add(10*time.Hour)) || cur.Threads["example-org/example-repo#12"].IsZero() {
		t.Fatalf("cursor %s", next)
	}

	// Again from the cursor: nothing new is archived twice, and the comments are asked since the last one.
	batches, _, _, err = c.Changes(context.Background(), next, 20)
	if err != nil || len(batches) != 0 {
		t.Fatalf("again: %d batches, %v", len(batches), err)
	}
	seen := requests()
	if q := seen[len(seen)-1]; !strings.Contains(q, "since="+url.QueryEscape(fixtureAt(10*time.Hour))) {
		t.Errorf("not asked since the last message: %s", q)
	}
}

type archiveCursor = gh.ArchiveCursor

const archiveSearchWindow = gh.ArchiveSearchWindow
