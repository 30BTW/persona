package parkwatch

import "testing"

func never() bool { return false }

// Requests during a sweep are one more sweep, not one each and not none.
func TestSweepGateCoalescesRequestsDuringASweep(t *testing.T) {
	var g SweepGate
	if !g.Request() || !g.Next(never) {
		t.Fatal("an idle gate did not run the requested sweep")
	}
	for range 3 {
		if g.Request() {
			t.Fatal("a request during a sweep started a second one beside it")
		}
	}
	if !g.Next(never) {
		t.Fatal("requests during the sweep were dropped")
	}
	if g.Next(never) {
		t.Fatal("three requests during one sweep ran more than one more sweep")
	}
	if !g.Request() {
		t.Fatal("the gate was not let go after the last sweep")
	}
}

// Nothing goes round again while stopping, and the gate is let go for the drain.
func TestSweepGateRunsNothingMoreWhileStopping(t *testing.T) {
	var g SweepGate
	if !g.Request() || !g.Next(never) {
		t.Fatal("an idle gate did not run the requested sweep")
	}
	g.Request()
	if g.Next(func() bool { return true }) {
		t.Fatal("a sweep went round again while stopping")
	}
	g.Wait() // returns: the gate was let go
	if !g.Request() || g.Next(func() bool { return true }) {
		t.Fatal("a sweep started while stopping")
	}
}

// A request that comes just as the holder lets the gate go is run by exactly one of them.
func TestSweepGateTakesARequestThatComesAtTheRelease(t *testing.T) {
	var g SweepGate
	if !g.Request() || !g.Next(never) {
		t.Fatal("an idle gate did not run the requested sweep")
	}
	calls, requester := 0, false
	held := g.Next(func() bool {
		calls++
		if calls == 2 { // after the holder found nothing pending and let go
			requester = g.Request()
		}
		return false
	})
	if held == requester {
		t.Fatalf("holder kept the gate %t, requester got it %t: the request must be run once", held, requester)
	}
	if !g.Next(never) {
		t.Fatal("the new holder did not run the request")
	}
	if g.Next(never) {
		t.Fatal("the request ran twice")
	}
}

// Wait holds the shutdown drain until the running sweep ends.
func TestSweepGateWaitWaitsForTheRunningSweep(t *testing.T) {
	var g SweepGate
	g.Wait() // idle: returns at once
	if !g.Request() || !g.Next(never) {
		t.Fatal("an idle gate did not run the requested sweep")
	}
	done := make(chan struct{})
	go func() { g.Wait(); close(done) }()
	select {
	case <-done:
		t.Fatal("Wait returned while a sweep ran")
	default:
	}
	if g.Next(never) {
		t.Fatal("a sweep went round with nothing requested")
	}
	<-done
}
