package db

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestConcurrentNotifyOccurrenceAcceptance(t *testing.T) {
	database := open(t)
	other := connectTestDB(t)
	var group sync.WaitGroup
	var accepted atomic.Int32
	start := make(chan struct{})
	for _, pool := range []*DB{database, other} {
		for range 4 {
			group.Go(func() {
				<-start
				won, err := pool.AcceptNotifyOccurrence(t.Context(), "manager", "installation", "ready:2026-W53")
				if err != nil {
					t.Error(err)
				}
				if won {
					accepted.Add(1)
				}
			})
		}
	}
	close(start)
	group.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("accepted one occurrence %d times", accepted.Load())
	}
	for _, scope := range [][2]string{{"another", "installation"}, {"manager", "reinstalled"}} {
		if won, err := database.AcceptNotifyOccurrence(t.Context(), scope[0], scope[1], "ready:2026-W53"); err != nil || !won {
			t.Fatalf("unrelated occurrence suppressed for %v: %v", scope, err)
		}
	}
}
