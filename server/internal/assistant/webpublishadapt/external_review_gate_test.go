package webpublishadapt_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestExternalReviewToolsGatedIndependentlyFromWebPublish(t *testing.T) {
	manager := integration.Manager(t)
	hub := newFakeHubClient()
	hub.cfg = assistantwire.ArtifactBusConfig{Enabled: true, PublicOrigin: "https://pages.example.com"}

	externalOn := false
	port := webpublishadapt.Bind(newFakeHost(hub), func() any { return manager }, func(_ context.Context, _, _ string, _, out any) error {
		if dst, ok := out.(*assistantwire.ReviewsListResult); ok {
			dst.Reviews = []assistantwire.ReviewShareSummary{{ID: "rev_1", Title: "Spec"}}
		}
		return nil
	})
	port.SetExternalReviews(func(context.Context) bool { return externalOn })
	ctx := t.Context()

	// 1. Default-off external-review: web_publish stays visible and callable; review tools are hidden & refused.
	tools := port.Tools(ctx)
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	if !slices.Equal(names, []string{"web_publish"}) {
		t.Fatalf("tools with external-review off = %v, want [web_publish]", names)
	}
	if _, ok := port.Tool(ctx, "review_shares_list"); ok {
		t.Fatal("review_shares_list must be hidden when external-review is off")
	}
	if _, ok := port.Tool(ctx, "review_comments_get"); ok {
		t.Fatal("review_comments_get must be hidden when external-review is off")
	}
	if port.OffersNative(ctx, "webpublishing_shares_list") || port.OffersNative(ctx, "webpublishing_comments_get") {
		t.Fatal("native review aliases must not be offered when external-review is off")
	}
	if _, err := port.Call(ctx, "local", "chat", "review_shares_list", json.RawMessage(`{}`)); err == nil {
		t.Fatal("review_shares_list call must be refused when external-review is off")
	}
	if _, err := port.Call(ctx, "local", "chat", "review_comments_get", json.RawMessage(`{"id":"rev_1"}`)); err == nil {
		t.Fatal("review_comments_get call must be refused when external-review is off")
	}
	// web_publish remains completely unaffected!
	pubOut, err := port.Call(ctx, "local", "chat", "web_publish", json.RawMessage(`{"action":"list"}`))
	if err != nil || !strings.Contains(pubOut, `"status":"listed"`) {
		t.Fatalf("web_publish broken while external-review off: out=%q err=%v", pubOut, err)
	}

	// 2. Enable external-review: review tools appear and execute cleanly alongside web_publish.
	externalOn = true
	tools = port.Tools(ctx)
	names = names[:0]
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	if !slices.Equal(names, []string{"web_publish", "review_shares_list", "review_comments_get"}) {
		t.Fatalf("tools with external-review on = %v, want all 3", names)
	}
	out, err := port.Call(ctx, "local", "chat", "review_shares_list", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "id: rev_1") {
		t.Fatalf("review_shares_list with external-review on: out=%q err=%v", out, err)
	}
}
