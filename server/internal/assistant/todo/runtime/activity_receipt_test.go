package runtime

import (
	"testing"
	"time"
)

func TestInboxCISharedEpisode(t *testing.T) {
	now := time.Now().UTC()
	r := activityReceipt{First: now, Latest: now, Owner: "one", HandedOff: true}
	if got := r.Observe(now.Add(time.Second), now.Add(-time.Second)); got.Owner != "one" || !got.HandedOff {
		t.Fatal("second poll stole the receipt")
	}
	if got := r.Observe(now.Add(2*time.Second), now.Add(time.Second)); got.Owner != "" || got.HandedOff {
		t.Fatal("new failure lost")
	}
}
