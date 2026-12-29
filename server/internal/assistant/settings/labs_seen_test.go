package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type labsTestHost struct {
	*platformtest.FakeBase
	broadcasts []assistantwire.LabsSeenEvent
}

func (h *labsTestHost) EnsureSettingsReadable(context.Context) error { return nil }

func (h *labsTestHost) AcknowledgeLabs(ctx context.Context, receipts []string) ([]string, bool, error) {
	var saved featurechoice.Settings
	if _, err := h.Store().Setting(ctx, "profile", &saved); err != nil {
		return nil, false, err
	}
	added, err := saved.Acknowledge(receipts)
	if err != nil {
		return nil, false, err
	}
	return saved.LabsSeen(), added, h.Store().PutSetting(ctx, "profile", saved)
}

func receiptsOf(ids []string) ([]string, error) {
	var request featurechoice.Settings
	raw, err := json.Marshal(map[string]any{"labs_seen": ids})
	if err == nil {
		err = json.Unmarshal(raw, &request)
	}
	if err != nil {
		return nil, err
	}
	return request.Receipts()
}

func (h *labsTestHost) BroadcastLabsSeen(_ context.Context, event assistantwire.LabsSeenEvent) {
	h.broadcasts = append(h.broadcasts, event)
}

func TestLabsSeenValidation(t *testing.T) {
	for _, id := range []string{" ", "a/b", "A", "_trial", strings.Repeat("a", 65)} {
		if _, err := receiptsOf([]string{id}); err == nil {
			t.Errorf("accepted invalid receipt %q", id)
		}
	}
	const maxLabsSeen = 64
	ids := make([]string, maxLabsSeen+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("trial-%02d", i)
	}
	if _, err := receiptsOf(ids); !errors.Is(err, featurechoice.ErrLabsSeenLimit) {
		t.Fatalf("oversized patch: %v", err)
	}
	h := &labsTestHost{FakeBase: platformtest.NewBase(t)}
	receipts, err := receiptsOf(ids[:maxLabsSeen])
	if err != nil {
		t.Fatal(err)
	}
	if err := PutLabsSeen(t.Context(), h, receipts); err != nil {
		t.Fatalf("the limit is inclusive: %v", err)
	}
	if err := PutLabsSeen(t.Context(), h, []string{ids[0], ids[maxLabsSeen]}); !errors.Is(err, featurechoice.ErrLabsSeenLimit) {
		t.Fatalf("oversized union: %v", err)
	}
	if err := PutLabsSeen(t.Context(), h, ids[:1]); err != nil || len(h.broadcasts) != 1 {
		t.Fatalf("a duplicate receipt at the limit changed the set: %v, events %v", err, h.broadcasts)
	}
}

func TestLabsSeenOnlyBroadcastsCommittedAdditions(t *testing.T) {
	h := &labsTestHost{FakeBase: platformtest.NewBase(t)}
	for _, patch := range [][]string{{" work_guide ", "terminal", "work_guide"}, {"terminal"}, {}} {
		ids, err := receiptsOf(patch)
		if err != nil {
			t.Fatal(err)
		}
		if err := PutLabsSeen(t.Context(), h, ids); err != nil {
			t.Fatal(err)
		}
	}
	events := h.broadcasts
	if len(events) != 1 || events[0].Type != assistantwire.LabsSeenEventType {
		t.Fatalf("events = %v", events)
	}
	if seen := events[0].LabsSeen; !slices.Equal(seen, []string{"terminal", "work_guide"}) {
		t.Fatalf("receipts = %v", seen)
	}
}
