//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
)

// A failed read of the "Please verify" asks leaves them unloaded: the next look reads them again, and nothing is written over
// the stored cards meanwhile (an empty map saved after the failure would forget them for good).
func TestAcceptanceFailedReadIsRetriedNotSavedOver(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	stored := map[string]*acceptance.Ask{"a": {MessageID: "m1", Messages: []string{"m1"}, AskedAt: time.Now().UTC().Add(-time.Hour)}}
	if err := st.memStore.PutSetting(ctx, acceptancetest.Key, stored); err != nil {
		t.Fatal(err)
	}
	storedAsks := func() map[string]*acceptance.Ask {
		t.Helper()
		var got map[string]*acceptance.Ask
		if _, err := st.memStore.Setting(ctx, acceptancetest.Key, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	st.failing(true)
	if s.accept.Ready(context.Background()) {
		t.Error("a failed read reported the asks as loaded")
	}
	if s.accept.Loaded() {
		t.Error("a failed read marked the asks loaded")
	}
	if id, _ := s.accept.CardTask("m1"); id != "" {
		t.Errorf("acceptFor while unreadable = %q, want none", id)
	}
	if s.accepted(ctx, "a", "") {
		t.Error("accepted while unreadable")
	}
	if list, n := s.snapshotUnaccepted(ctx, time.UTC); len(list) != 0 || n != 0 {
		t.Errorf("snapshotUnaccepted while unreadable = %v, %d", list, n)
	}

	// A write meant for a book that cannot be read must not put the little this process knows over the stored cards.
	s.accept.Briefed(ctx, map[string]time.Time{"a": stored["a"].AskedAt}, true)
	st.failing(false)
	if got := storedAsks(); got["a"] == nil || got["a"].MessageID != "m1" {
		t.Fatalf("stored asks after a save while unloaded = %v, want a: m1", got)
	}

	if !s.accept.Ready(context.Background()) {
		t.Error("the read after recovery failed")
	}
	if id, _ := s.accept.CardTask("m1"); id != "a" {
		t.Errorf("acceptFor after recovery = %q, want a", id)
	}
	if a := askOf(s, "a"); a == nil || a.MessageID != "m1" {
		t.Errorf("ask a after recovery = %+v", a)
	}
}
