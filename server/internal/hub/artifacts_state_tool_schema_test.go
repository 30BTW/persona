//go:build !hub_shard || hub_artifacts

package hub

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
	artifactowner "github.com/nwverse/persona/server/internal/hub/artifacts"
	"github.com/nwverse/persona/server/internal/mcptoolgolden"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
	"github.com/nwverse/persona/server/internal/update"
)

func TestWebPublishToolSchemaPortableForGemini(t *testing.T) {
	h := newTestHub(t)
	fakeExtOf(h).installations = integration.Manager(t)
	h.cfg.Artifacts = &artifactowner.ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	connectAssistant(t, h)
	var found, reviews []proto.Tool
	eventually(t, 10*time.Second, "the web_publish tool registration", func() bool {
		found = nil
		reviews = nil
		for _, tl := range h.mcpTools(true) {
			switch tl.Name {
			case "review_shares_list", "review_comments_get":
				reviews = append(reviews, tl)
			case assistantwire.ArtifactToolName:
				found = append(found, tl)
			}
		}
		return len(found) == 1
	})
	if update.ThisEdition.Marker() == "" {
		mcptoolgolden.CheckList(t, mcptoolgolden.Dir, "publishing-reviews", reviews)
	} else {
		requireThat(t, len(reviews) == 0, "a build without external-review offers %d review tools", len(reviews))
	}
	requireThat(t, len(found) == 1, "web_publish is offered %d times with artifacts.public_origin configured, want once", len(found))
	if problems := toolschema.Problems(found[0].InputSchema); len(problems) > 0 {
		t.Fatalf("web_publish schema has Gemini problems: %v", problems)
	}
	assertNoEmptyToolEnums(t, found)
	assertToolSchemaTypes(t, found)
}
