package syncjob

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// slowHost has no account, and takes a while to say so. Each look of the scheduler asks it once.
type slowHost struct {
	Host
	took  time.Duration
	looks chan time.Time // when each look began
}

func (h slowHost) RecordsScan(context.Context, wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	h.looks <- time.Now()
	time.Sleep(h.took) // sleep-ok: the clock is synctest's
	return wire.RecordsScanResult{}, nil
}

// loopOver starts the scheduler. end stops it and waits for the look it is in.
func loopOver(t *testing.T, host Host) (end func()) {
	s := New(nil, time.Now)
	s.Use(host)
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.Loop(ctx)
	}()
	return func() {
		stop()
		<-ended
	}
}

func TestLoopLooksEveryFiveMinutesHoweverLongALookTakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := slowHost{took: 3 * time.Minute, looks: make(chan time.Time, 1)}
		defer loopOver(t, host)()
		first := <-host.looks
		for i := 1; i <= 3; i++ {
			if after, want := (<-host.looks).Sub(first), time.Duration(i)*5*time.Minute; after != want {
				t.Fatalf("look %d began %v after the first, want %v", i+1, after, want)
			}
		}
	})
}

func TestLoopEndsWithTheLookItIsStoppedIn(t *testing.T) {
	for range 20 { // with the stop and the next look both waiting, which one it sees first is chance
		synctest.Test(t, func(t *testing.T) {
			host := slowHost{took: 6 * time.Minute, looks: make(chan time.Time, 2)}
			end := loopOver(t, host)
			<-host.looks
			end()
			if len(host.looks) > 0 {
				t.Fatal("it looked again after it was stopped")
			}
		})
	}
}
