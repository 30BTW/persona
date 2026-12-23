package fleetlive

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// bufHost records, for each round's read of machine "mac", the array the round was handed and the array it wrote
// into, so a test can tell a round that copied over a kept list from one that took a new array.
type bufHost struct {
	*liveTestHost
	mu    sync.Mutex
	reads []bufRead
}

type bufRead struct {
	handed, wrote *proto.Session // first row of the array handed in / written (nil: none)
	handedCap     int
}

func firstRow(list []proto.Session) *proto.Session {
	if cap(list) == 0 {
		return nil
	}
	return &list[:1][0]
}

func (h *bufHost) ReadRound() RoundReader { return h }

func (h *bufHost) DecoratedInto(machine string, buf []proto.Session) []proto.Session {
	h.mu.Lock()
	rows := append([]proto.Session(nil), h.sessions...)
	h.mu.Unlock()
	out := append(buf[:0], rows...)
	h.mu.Lock()
	h.reads = append(h.reads, bufRead{handed: firstRow(buf), wrote: firstRow(out), handedCap: cap(buf)})
	h.mu.Unlock()
	return out
}

func (h *bufHost) shrinkTo(n int) {
	h.mu.Lock()
	h.sessions = h.sessions[:n]
	h.mu.Unlock()
}

func (h *bufHost) readsSoFar() []bufRead {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]bufRead(nil), h.reads...)
}

func newBufHost(t *testing.T, n int) *bufHost {
	t.Helper()
	sessions := make([]proto.Session, n)
	for i := range sessions {
		sessions[i] = proto.Session{MachineID: "mac", SessionID: "s-" + string(rune('a'+i)), State: proto.StateWorking}
	}
	return &bufHost{liveTestHost: &liveTestHost{
		fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t), sessions: sessions},
		hub:      &stubHub{},
		devs:     stubDevices{},
	}}
}

// advance moves the bubble's clock on by d through a timer the bubble tracks, then waits for the loop to settle.
func advance(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

// runLoop runs Loop under the bubble's clock until stop is called, which waits for it to return.
func runLoop(c *Component) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Loop(ctx)
	}()
	synctest.Wait()
	return func() {
		cancel()
		<-done
	}
}

// A quiet fleet's 15 s looks copy over the array the first look took: after it, no look hands the read a nil buffer
// or writes into a new array (#39826).
func TestQuietLooksCopyOverTheKeptArrays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newBufHost(t, 4)
		stop := runLoop(New(h))
		for range 5 {
			advance(15 * time.Second)
		}
		stop()
		reads := h.readsSoFar()
		if len(reads) != 5 {
			t.Fatalf("%d reads over five looks, want 5", len(reads))
		}
		if reads[0].handed != nil {
			t.Fatalf("the first look was handed an array: %+v", reads[0])
		}
		for i, r := range reads[1:] {
			if r.handed == nil || r.handed != reads[0].wrote || r.wrote != reads[0].wrote {
				t.Fatalf("look %d did not copy over the first look's array: %+v (first wrote %p)", i+2, r, reads[0].wrote)
			}
		}
	})
}

// Signal rounds and looks share the same kept arrays, in either order.
func TestSignalRoundsAndLooksShareTheKeptArrays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newBufHost(t, 3)
		c := New(h)
		stop := runLoop(c)
		c.LiveChanged(false)
		advance(200 * time.Millisecond)
		advance(15 * time.Second)
		c.LiveChanged(false)
		advance(200 * time.Millisecond)
		stop()
		reads := h.readsSoFar()
		if len(reads) != 3 {
			t.Fatalf("%d reads, want 3 (signal, look, signal)", len(reads))
		}
		for i, r := range reads[1:] {
			if r.handed != reads[0].wrote {
				t.Fatalf("round %d was not handed the kept array: %+v", i+2, r)
			}
		}
	})
}

// A list that shrank well below its array gives the array back: the next round takes one the list's size, so what
// a quiet fleet keeps is bounded by the fleet as it is now. A list that grew takes a new array and keeps it.
func TestKeptArrayFollowsTheFleetSize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newBufHost(t, 24)
		stop := runLoop(New(h))
		advance(15 * time.Second) // look 1: 24 rows into a new array
		h.shrinkTo(2)
		advance(15 * time.Second) // look 2: 2 rows over the 24-row array, which is then given back
		advance(15 * time.Second) // look 3: a new, small array
		advance(15 * time.Second) // look 4: over look 3's array
		stop()
		reads := h.readsSoFar()
		if len(reads) != 4 {
			t.Fatalf("%d reads, want 4", len(reads))
		}
		if reads[1].handed != reads[0].wrote {
			t.Fatalf("look 2 was not handed look 1's array")
		}
		if reads[2].handed != nil {
			t.Fatalf("look 3 was handed the oversized array (cap %d) after the list shrank to 2", reads[2].handedCap)
		}
		if reads[3].handed == nil || reads[3].handed != reads[2].wrote || reads[3].handedCap > 2*2+keepSlack {
			t.Fatalf("look 4 did not copy over look 3's small array: %+v", reads[3])
		}
	})
}

// keepList bounds what it keeps and clears the rows a shorter list leaves behind in the same array.
func TestKeepListBoundsAndClears(t *testing.T) {
	arr := make([]proto.Session, 10)
	for i := range arr {
		arr[i].SessionID = "old"
	}
	kept := map[string][]proto.Session{"mac": arr}
	keepList(kept, "mac", arr[:6])
	if got := kept["mac"]; len(got) != 6 || cap(got) != 10 {
		t.Fatalf("a list using most of its array is kept: len %d cap %d", len(got), cap(got))
	}
	for i := 6; i < 10; i++ {
		if arr[i].SessionID != "" {
			t.Fatalf("row %d left behind was not cleared", i)
		}
	}
	keepList(kept, "mac", arr[:1])
	if _, ok := kept["mac"]; !ok {
		t.Fatalf("cap 10 is within 2*1+%d: still kept", keepSlack)
	}
	big := make([]proto.Session, 1, 40)
	keepList(kept, "mac", big)
	if _, ok := kept["mac"]; ok {
		t.Fatal("an array four times past its list is given back")
	}
	keepList(kept, "mac", nil)
	if got, ok := kept["mac"]; !ok || got != nil {
		t.Fatalf("an empty list with no array is kept as is: %v %v", got, ok)
	}
}
