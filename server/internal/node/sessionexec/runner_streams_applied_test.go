package sessionexec

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestAwaitAppliedWaitsForTheReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewRunnerStreams(3)
		out := s.Reader(RunnerStdout)
		s.AwaitApplied(t.Context(), 3, time.Hour) // nothing to replay
		done := make(chan struct{})
		go func() { defer close(done); s.AwaitApplied(t.Context(), 4, time.Hour) }()
		returned := func() bool {
			synctest.Wait()
			select {
			case <-done:
				return true
			default:
				return false
			}
		}
		go func() { _ = s.Hand(RunnerStdout, 4, []byte("turn/completed\n")) }()
		if _, err := out.Read(make([]byte, 64)); err != nil || returned() {
			t.Fatalf("returned while the line was still being handled: %v", err)
		}
		go func() { _, _ = out.Read(make([]byte, 64)) }() // back for more
		if !returned() {
			t.Fatal("still waiting after the line was applied")
		}
		start := time.Now()
		s.AwaitApplied(context.Background(), 9, time.Second)
		if waited := time.Since(start); waited != time.Second {
			t.Fatalf("waited %v for output that never comes, want the bound", waited)
		}
		s.CloseWrite()
	})
}
