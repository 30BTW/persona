// Rows stored before arrivals were stamped count as arrived when they were last updated.
package record

import (
	"testing"
	"time"
)

func TestInboxArrivedOfLegacyRows(t *testing.T) {
	it := &InboxItem{ID: "a", Last: "1"}
	if !it.ArrivedAfter(time.Now()) {
		t.Fatal("an unstamped item counts as arrived")
	}
	now := time.Now()
	it.Arrived(now)
	if it.ArrivedAfter(now) || !it.ArrivedAfter(now.Add(-time.Second)) {
		t.Fatal("stamped arrival")
	}
	it.Arrived(now.Add(time.Hour)) // the same Last: kept
	if !it.ArrivedAt.Equal(now) {
		t.Fatal("re-stamped without anything new")
	}
	if l := it.Listed(); l.ArrivedOf != "" || !l.ArrivedAt.IsZero() {
		t.Fatal("bookkeeping listed")
	}
}
