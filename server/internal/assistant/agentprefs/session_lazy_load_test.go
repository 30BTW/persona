package agentprefs

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

// A cold read answers "not hidden" and "not snoozed" until the store loads. An empty persisted
// map confirms exactly that answer, so it must not republish the fleet; persisted entries change
// the decoration and must trigger one immediate refresh.
func TestLazyVisibilityAndSnoozeLoadRepublishOnlyWithEntries(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	until := now.Add(2 * time.Hour)

	for _, kind := range []string{"hidden", "snooze"} {
		for _, seed := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: " empty store", true: " persisted entry"}[seed], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					st := &platformtest.MemStore{}
					h := &fakeHost{FakeBase: platformtest.NewBase(t), owner: &fakeOwner{}}
					h.SetStore(st)
					c := New(h, WithCanonicalMachine(func(m string) string { return m }), WithClock(func() time.Time { return now }))

					if seed {
						if kind == "hidden" {
							entries := map[string]hiddenSessionEntry{
								hiddenSessionKey("mac", "s1"): {MachineID: "mac", SessionID: "s1", HiddenAt: now.Add(-time.Minute)},
							}
							if err := st.PutSetting(context.Background(), sessionsHiddenKey, entries); err != nil {
								t.Fatal(err)
							}
						} else {
							entries := map[string]snoozeEntry{
								snoozeKey("mac", "s1"): {MachineID: "mac", SessionID: "s1", SnoozedAt: now.Add(-time.Minute), Until: until},
							}
							if err := st.PutSetting(context.Background(), agentsSnoozedKey, entries); err != nil {
								t.Fatal(err)
							}
						}
					}

					if kind == "hidden" {
						if c.IsSessionHidden("mac", "s1", nil) {
							t.Fatal("unloaded hidden state must answer visible")
						}
						synctest.Wait()
						if c.hiddenSnap.Load() == nil {
							t.Fatal("lazy hidden load did not finish")
						}
						if got := c.IsSessionHidden("mac", "s1", nil); got != seed {
							t.Fatalf("hidden after load = %v, want %v", got, seed)
						}
					} else {
						if got, _ := c.SnoozedEntry("mac", "s1", nil, now); !got.IsZero() {
							t.Fatal("unloaded snooze state must answer no deadline")
						}
						synctest.Wait()
						if c.snoozeSnap.Load() == nil {
							t.Fatal("lazy snooze load did not finish")
						}
						got, _ := c.SnoozedEntry("mac", "s1", nil, now)
						if seed && !got.Equal(until) {
							t.Fatalf("snooze after load = %v, want %v", got, until)
						}
						if !seed && !got.IsZero() {
							t.Fatalf("empty snooze store produced a deadline: %v", got)
						}
					}

					// Once loaded, further reads neither reload nor republish.
					synctest.Wait()
					h.mu.Lock()
					refreshes := h.refreshes
					h.mu.Unlock()
					want := 0
					if seed {
						want = 1
					}
					if refreshes != want {
						t.Fatalf("UnreadChanged(true) calls = %d, want %d", refreshes, want)
					}
				})
			})
		}
	}
}
