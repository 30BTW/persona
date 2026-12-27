package devices

import (
	"testing"
	"time"
)

// TestSetPageCommonClearsMoreWithoutCursor pins the phone-page consistency
// boundary: has_more with an empty next cursor must not reach the UI as a
// forward affordance that silently returns the first page.
func TestSetPageCommonClearsMoreWithoutCursor(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	empty := &Page[Summary]{}
	setPageCommon(empty, "phone-1", now.Add(-time.Hour), now, relayPageHead{
		HasMore:    true,
		NextCursor: "",
	})
	if empty.HasMore {
		t.Fatal("HasMore with an empty cursor must be normalized to false")
	}

	withCursor := &Page[Summary]{}
	setPageCommon(withCursor, "phone-1", now.Add(-time.Hour), now, relayPageHead{
		HasMore:    true,
		NextCursor: "cursor-1",
	})
	if !withCursor.HasMore || withCursor.NextCursor != "cursor-1" {
		t.Fatalf("valid continuation must be preserved: %+v", withCursor)
	}
}
