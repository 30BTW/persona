package externalsourcestore_test

import (
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestGitHubOverlapKeepsEarlierClaims(t *testing.T) {
	store := open(t)
	claim := func(owner string, want bool, ids ...string) {
		t.Helper()
		var events []w.ExternalInboxEvent
		for _, id := range ids {
			events = append(events, w.ExternalInboxEvent{Key: id, Ref: ref{Provider: "github"}, EventID: w.ExternalEventID(id)})
		}
		if ok, err := store.ClaimLegacyExternalInbox(t.Context(), events, owner, time.Now()); err != nil || ok != want {
			t.Fatalf("%s %v: got %t, %v, want %t", owner, ids, ok, err, want)
		}
	}
	// The original version may still be waiting for a send acknowledgement.
	claim("old_task", true, "a")
	claim("new_task", true, "a", "b")
	claim("new_task", false, "a")
	claim("old_task", true, "a")
	claim("old_task", false, "b")
	claim("another_task", false, "a", "b")
	// A pre-upgrade batch stored the same opaque owner on every row.
	claim("old_batch", true, "c", "d")
	store = open(t)
	claim("old_batch", true, "c", "d")
	claim("next_batch", true, "c", "d", "e")
	claim("next_batch", false, "c", "d")
	claim("other_batch", false, "e")
}
