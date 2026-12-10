package uiplacementshttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPrivateSavedPromptPlacementInventoryFitsOneRow(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "assistant", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil)
	call := func(method string, body []byte) *httptest.ResponseRecorder {
		return uiPlacementRequest(mux, method, "/api/v1/managers/assistant/navigation/placements", "example-hub", "full", body)
	}

	// A Manager running Phase 1 has already initialized the private layout without any registered entries.
	original := response[assistantwire.UIPlacementState](t, call(http.MethodGet, nil), http.StatusOK)
	text := strings.Repeat("📝", saved.PromptTextMax)
	prompts := make([]saved.Prompt, saved.PromptsMax)
	for i := range prompts {
		prompts[i] = saved.Prompt{
			ID:   fmt.Sprintf("sp%d", 1_797_000_000_000_000_000+int64(i)),
			Name: fmt.Sprintf("private-prompt%018d", i),
			Text: text,
		}
	}
	if err := store.PutSetting(t.Context(), saved.PromptsKey, prompts); err != nil {
		t.Fatal(err)
	}
	preview := response[assistantwire.UIPlacementState](t, call(http.MethodGet, nil), http.StatusOK)
	if preview.Layout.Revision != original.Layout.Revision || len(preview.Effective[0].Entries) != 0 {
		t.Fatalf("recommendation changed the accepted layout: %+v", preview.Layout)
	}
	entries := preview.Recommendation.Baseline[0].Entries
	if len(entries) != saved.PromptsMax {
		t.Fatalf("recommendation has %d entries, want %d", len(entries), saved.PromptsMax)
	}
	targets := make([]assistantwire.UIPlacementConfirmation, len(entries))
	for i, entry := range entries {
		if entry.ID.String() != "saved-prompt/fill_draft/"+prompts[i].ID ||
			entry.Binding == nil || !slices.Equal(entry.Binding.Hosts, []string{"web"}) ||
			entry.Visibility != assistantwire.UIPlacementVisibilityMore {
			t.Fatalf("unexpected placement for %s: %+v", prompts[i].ID, entry)
		}
		targets[i] = assistantwire.UIPlacementConfirmation{
			Target: assistantwire.UIPlacementTarget{Scope: "global", RegionID: privateComposer, ID: entry.ID},
			Leaf:   assistantwire.UIPlacementLeafBinding,
		}
	}
	patch := func(revision assistantwire.UIPlacementRevision, ops ...assistantwire.UIPlacementOp) *httptest.ResponseRecorder {
		return call(http.MethodPatch, encode(t, assistantwire.UIPlacementPatch{Owner: preview.Layout.Owner, Revision: revision, Operations: ops}))
	}
	adopt := assistantwire.UIPlacementOp{
		Op: assistantwire.UIPlacementOpAdoptRecommendation, Revision: preview.Layout.Revision,
		RecommendationDigest: preview.Recommendation.Digest, Confirmed: targets,
	}
	revision := response[assistantwire.UIPlacementReceipt](t, patch(preview.Layout.Revision, adopt), http.StatusOK).Layout.Revision
	edits := make([]assistantwire.UIPlacementOp, len(targets))
	for i := range targets {
		edits[i] = assistantwire.UIPlacementOp{
			Op: assistantwire.UIPlacementOpSetVisibility, Target: &targets[i].Target,
			Visibility: assistantwire.UIPlacementVisibilityHidden,
		}
	}
	response[assistantwire.UIPlacementRejection](t, patch(revision, edits[:maxOperations+1]...), http.StatusBadRequest)
	for batch := range slices.Chunk(edits, maxOperations) {
		revision = response[assistantwire.UIPlacementReceipt](t, patch(revision, batch...), http.StatusOK).Layout.Revision
	}
	accepted := response[assistantwire.UIPlacementState](t, call(http.MethodGet, nil), http.StatusOK)
	if got := accepted.Effective[0].Entries; len(got) != len(entries) || slices.ContainsFunc(got, func(e assistantwire.UIPlacementEntry) bool {
		return e.Visibility != assistantwire.UIPlacementVisibilityHidden
	}) {
		t.Fatalf("the inventory and all of its overrides did not survive: %d entries", len(got))
	}
	row, _ := store.Raw(settingKey(preview.Layout.Owner))
	if len(row) == 0 || len(row) > maxRecordBytes || bytes.Contains(row, []byte("private-prompt")) || bytes.Contains(row, []byte("📝")) {
		t.Fatalf("layout exceeded its limit or stored prompt content (%d bytes)", len(row))
	}
	t.Logf("%d prompts of %d characters and %d overrides fit in one %d-byte layout row", len(prompts), saved.PromptTextMax, len(edits), len(row))
}

func TestPrivateSavedPromptPlacementLookupFailureKeepsTheLayout(t *testing.T) {
	store := &platformtest.MemStore{}
	store.FailKey(saved.PromptsKey, errors.New("prompt library read failed"))
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "assistant", func() Store { return store }, nil, nil)
	const path = "/api/v1/managers/assistant/navigation/placements"
	const hub = "example-hub"
	const role = "full"
	requireUnavailable := func(method string, body []byte) {
		t.Helper()
		if w := uiPlacementRequest(mux, method, path, hub, role, body); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s returned %d, want 503", method, w.Code)
		}
	}
	requireUnavailable(http.MethodGet, nil)
	if len(store.RawPrefix("ui_placements/")) != 0 {
		t.Fatal("a failed library read initialized a layout")
	}
	response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, hub, role, nil), http.StatusOK)
	store.FailKey(saved.PromptsKey, nil)
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, hub, role, nil), http.StatusOK)
	key := settingKey(state.Layout.Owner)
	row, _ := store.Raw(key)
	store.FailKey(saved.PromptsKey, errors.New("prompt library read failed"))
	requireUnavailable(http.MethodPatch, encode(t, assistantwire.UIPlacementPatch{
		Owner: state.Layout.Owner, Revision: state.Layout.Revision, Operations: []assistantwire.UIPlacementOp{setLimit(privateComposer, 1)},
	}))
	if current, _ := store.Raw(key); !bytes.Equal(current, row) {
		t.Fatal("a failed library read changed the committed private layout")
	}
}
