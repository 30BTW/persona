package socketflow

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestToolResultDeliversToWaiter(t *testing.T) {
	p := &PhoneReplies{}
	answer, finish := p.Begin("c1")
	want := proto.TextResult("hello", false)
	p.Deliver("c1", want)
	select {
	case got := <-answer:
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("result = %+v, want %+v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("tool result was not delivered")
	}

	// An unknown call id is ignored rather than blocking.
	p.Deliver("nope", proto.TextResult("x", false))

	// Two ids interleave without cross-delivery.
	a, finishA := p.Begin("a")
	b, finishB := p.Begin("b")
	p.Deliver("b", proto.TextResult("b", false))
	p.Deliver("a", proto.TextResult("a", false))
	select {
	case got := <-b:
		if got.Content[0].Text != "b" {
			t.Fatalf("b got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("b did not receive")
	}
	select {
	case got := <-a:
		if got.Content[0].Text != "a" {
			t.Fatalf("a got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("a did not receive")
	}
	finishA()
	finishB()

	// A full one-slot buffer drops the next frame and returns promptly; the
	// first item is still readable.
	full, finishFull := p.Begin("full")
	first := proto.TextResult("first", false)
	second := proto.TextResult("second", false)
	p.Deliver("full", first)
	done := make(chan struct{})
	go func() {
		p.Deliver("full", second)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("deliver blocked on a full slot")
	}
	select {
	case got := <-full:
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("buffered result = %+v, want first %+v", got, first)
		}
	case <-time.After(time.Second):
		t.Fatal("first result not readable")
	}
	finishFull()

	// After cleanup a late delivery has nowhere to go and cannot be read.
	late, finishLate := p.Begin("late")
	p.Deliver("late", proto.TextResult("queued", false))
	<-late
	finishLate()
	p.Deliver("late", proto.TextResult("late", false))
	select {
	case got := <-late:
		t.Fatalf("delivery after finish enqueued %+v", got)
	case <-time.After(100 * time.Millisecond):
	}

	finish()

	// Concurrent begin/deliver/finish: every waiter receives its own id, and no
	// registered waiter remains; the run is checked with -race.
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("race-%d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch, done := p.Begin(id)
			go func() {
				p.Deliver(id, proto.TextResult(id, false))
			}()
			select {
			case got := <-ch:
				if len(got.Content) != 1 || got.Content[0].Text != id {
					t.Errorf("waiter %s received %+v, want its own result", id, got)
				}
			case <-time.After(time.Second):
				t.Errorf("waiter %s timed out", id)
			}
			done()
		}()
	}
	wg.Wait()
	p.mu.Lock()
	left := len(p.waiting)
	p.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d waiters left after cleanup", left)
	}
}
