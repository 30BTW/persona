//go:build !unix

package tuisubmit

import "testing"

func TestQueuePathNeedsJournalLocks(t *testing.T) {
	if path := QueuePath("input.json"); path != "" {
		t.Fatalf("queue changes would stage in %q, which cannot be locked here", path)
	}
}
