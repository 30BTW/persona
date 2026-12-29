package livesnapshot

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestCacheRunsOneReadAtATime(t *testing.T) {
	var c Cache
	now := time.Now()
	last, first, start := c.Refresh(now, time.Minute)
	if !start || first == nil || last.Snapshot() != nil {
		t.Fatalf("an empty cache starts a read: %v %v", start, first)
	}
	if _, again, start := c.Refresh(now, time.Minute); start || again != first {
		t.Fatal("a read under way is joined, not repeated")
	}
	snap := &prompts.Snapshot{}
	c.Publish(snap, nil, false, time.Second, now)
	last, in, start := c.Refresh(now, time.Minute)
	if start || in != nil || last.Snapshot() != snap || last.Took() != time.Second || c.InFlight() != nil {
		t.Fatalf("a fresh reading needs no new read: %v %v %+v", start, in, last)
	}
}

func TestCacheStaleOldReset(t *testing.T) {
	var c Cache
	now := time.Now()
	c.Publish(&prompts.Snapshot{}, nil, false, 0, now)
	c.Old(now, time.Minute)
	if at := c.Read().At(); !at.Equal(now.Add(-time.Minute)) {
		t.Fatalf("Old: %v", at)
	}
	c.Old(now.Add(-time.Hour), time.Minute)
	c.Stale()
	if last := c.Read(); !last.At().IsZero() || last.Snapshot() == nil {
		t.Fatal("Stale keeps the snapshot and drops its time")
	}
	c.Reset()
	if c.Read().Snapshot() != nil {
		t.Fatal("Reset keeps the snapshot")
	}
}
