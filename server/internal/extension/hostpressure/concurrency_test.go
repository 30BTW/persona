package hostpressure

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
)

// Readers, the running sampler, foreground providers, installs and Stop all at once (meant for go test -race). A
// reader that changes the reasons it was given changes nobody else's answer, and the snapshot file stays valid.
func TestConcurrentUse(t *testing.T) {
	dir := t.TempDir()
	defer ProvideForeground(func() pressurewire.Foreground { return pressurewire.Foreground{DBWaiting: 1} })()
	h := startHarness(t, context.Background(), options{runtimeDir: dir, src: &sources{foreground: readForeground}})
	if err := <-h.steps; err != nil {
		t.Fatal(err)
	}
	quit := make(chan struct{})
	var readers sync.WaitGroup
	for i := range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-quit:
					return
				default:
				}
				c := Current(time.Now())
				for j := range c.Reasons {
					c.Reasons[j] = "changed by a reader"
				}
				undo := ProvideForeground(func() pressurewire.Foreground { return pressurewire.Foreground{Active: int64(i)} })
				undo()
				other := newSampler(sources{})
				other.Sample(t0)
				Install(other)()
			}
		}()
	}
	for range 20 {
		if err := h.step(t); err != nil {
			t.Fatal(err)
		}
		checkSnapshotFile(t, h.run.Path())
	}
	var stops sync.WaitGroup
	for range 2 {
		stops.Add(1)
		go func() {
			defer stops.Done()
			h.run.Stop()
		}()
	}
	stops.Wait()
	close(quit)
	readers.Wait()
	noTemporaries(t, dir)
	checkSnapshotFile(t, h.run.Path())
}

// Sample and Current hand out reasons of their own.
func TestSnapshotsDoNotShareReasons(t *testing.T) {
	s := newSampler(sources{foreground: func() (pressurewire.Foreground, bool) { return pressurewire.Foreground{DBWaiting: 1}, true }})
	got := s.Sample(t0)
	if len(got.Reasons) == 0 {
		t.Fatalf("no reasons: %+v", got)
	}
	want := got.Reasons[0]
	got.Reasons[0] = "changed"
	if c := s.Current(t0); c.Reasons[0] != want {
		t.Fatalf("Sample shared its reasons: %v", c.Reasons)
	}
	c := s.Current(t0)
	c.Reasons[0] = "changed"
	if again := s.Current(t0); again.Reasons[0] != want {
		t.Fatalf("Current shared its reasons: %v", again.Reasons)
	}
}
