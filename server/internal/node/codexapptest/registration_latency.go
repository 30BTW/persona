package codexapptest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// MeasureRegistration reports the latency of a distinct, fresh assistant in
// ns/start. The standard ns/op also includes a fresh registry, the competing
// writer and joining it. Only the history writer uses the delayed Stat.
func MeasureRegistration(b *testing.B, newRegistry func(string) Registry) {
	b.Setenv("CODEX_HOME", "")
	root := b.TempDir()
	old, next := filepath.Join(root, "old.jsonl"), filepath.Join(root, "next.jsonl")
	for _, path := range []string{old, next} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	const fresh = "50923456-1000-4000-8000-000000000002"
	for _, pause := range []time.Duration{0, 2 * time.Millisecond} {
		b.Run(pause.String(), func(b *testing.B) {
			var latency time.Duration
			var early int
			for b.Loop() {
				r := newRegistry(root)
				home := r.Inventory().LegacyHome
				if r.Register(home, historyThread, old, false, os.Stat) == "" {
					b.Fatal("missing history source")
				}
				entered, release, done := make(chan struct{}), make(chan struct{}), make(chan string, 1)
				released := false
				go func() {
					paused := false
					done <- r.Register(home, historyThread, next, false, func(path string) (os.FileInfo, error) {
						if path == old && !paused {
							paused = true
							entered <- struct{}{}
							if pause > 0 {
								timer := time.NewTimer(pause)
								select {
								case <-release:
									released = true
								case <-timer.C:
								}
								timer.Stop()
							}
						}
						return os.Stat(path)
					})
				}()
				select {
				case <-entered:
				case <-done:
					b.Fatal("history path comparison was skipped")
				}
				started := time.Now()
				id := r.Start(home, fresh, "")
				latency += time.Since(started)
				close(release)
				if <-done != historyThread {
					b.Fatal("history registration failed")
				}
				if released {
					early++
				}
				if id != fresh {
					b.Fatalf("fresh registration = %q", id)
				}
			}
			b.ReportMetric(float64(latency.Nanoseconds())/float64(b.N), "ns/start")
			if pause > 0 {
				b.ReportMetric(100*float64(early)/float64(b.N), "early-%")
			}
		})
	}
}
