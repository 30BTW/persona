package orchestrator

import (
	"sync"
	"testing"
)

// Concurrent Get callers (such as two runtime connections arriving at startup)
// must assemble the windows owner once and share the same instance.
func TestWindowsHolderConcurrentInit(t *testing.T) {
	h := &WindowsHolder{}
	const workers = 8
	got := make([]*Windows, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			got[i] = h.Get(Sources{}, Ports{}, t.TempDir(), t.TempDir(), nil, nil)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 1; i < workers; i++ {
		if got[i] != got[0] {
			t.Fatalf("worker %d got a distinct windows instance", i)
		}
	}
}

// Path binding is immutable in production but must stay race-free when the
// node root re-syncs home/data paths concurrently with snapshots.
func TestWindowsPathBindingConcurrent(t *testing.T) {
	w := NewWindows(Sources{}, Ports{}, "/home", "/data", nil, nil, nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 300; j++ {
				_ = w.Dir()
				w.EnsurePaths("/home", "/data")
			}
		}(i)
	}
	wg.Wait()
	if got := w.Dir(); got != "/data" {
		t.Fatalf("dir = %q, want /data", got)
	}
}
