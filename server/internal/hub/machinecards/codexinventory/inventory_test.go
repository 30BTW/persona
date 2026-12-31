package codexinventory

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type memorySettings struct {
	mu     sync.Mutex
	values map[string]proto.CodexConfig
	onPut  func(key string, cfg proto.CodexConfig)
}

func (s *memorySettings) Setting(_ context.Context, key string, out any) (bool, error) {
	if _, ok := out.(*[]string); ok {
		return false, nil // no blocked directories
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, ok := s.values[key]
	if !ok {
		return false, nil
	}
	*(out.(*proto.CodexConfig)) = cfg
	return true, nil
}

func (s *memorySettings) PutSetting(_ context.Context, key string, v any) error {
	cfg := v.(proto.CodexConfig)
	if s.onPut != nil {
		s.onPut(key, cfg)
	}
	s.mu.Lock()
	if s.values == nil {
		s.values = map[string]proto.CodexConfig{}
	}
	s.values[key] = cfg
	s.mu.Unlock()
	return nil
}

type testGate struct {
	mu     sync.Mutex
	paused bool
}

func (g *testGate) BeginOrDefer(onPaused func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paused {
		onPaused()
		return false
	}
	return true
}

func (g *testGate) End() {}

func (g *testGate) resume() {
	g.mu.Lock()
	g.paused = false
	g.mu.Unlock()
}

// Deferred Codex inventory writes cannot overwrite a newer post-resume report.
func TestResumedCodexInventoryCannotOverwriteNewerReport(t *testing.T) {
	for _, tc := range []struct {
		name             string
		lockBeforeResume bool
	}{
		{"newer report arrives while resumed write is in flight", false},
		{"newer report arrives before resumed worker acquires write lock", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const machine = "box"
			store := &memorySettings{}
			gate := &testGate{paused: true}
			q := &Queue{}
			save := NewSave(store, gate, nil, nil)
			oldCfg := proto.CodexConfig{LegacyHome: "/old-home"}
			newCfg := proto.CodexConfig{LegacyHome: "/new-home"}
			q.Remember(machine, oldCfg, "")

			var workers sync.WaitGroup
			if tc.lockBeforeResume {
				e := q.entryOf(machine)
				e.writeMu.Lock()
				gate.resume()
				workers.Add(1)
				go func() { defer workers.Done(); q.Flush(machine, save) }()
				q.Remember(machine, newCfg, "")
				workers.Add(1)
				go func() { defer workers.Done(); q.Flush(machine, save) }()
				e.writeMu.Unlock()
			} else {
				inOldPut := make(chan struct{})
				releaseOld := make(chan struct{})
				var once sync.Once
				store.onPut = func(_ string, cfg proto.CodexConfig) {
					if cfg.LegacyHome == "/old-home" {
						once.Do(func() {
							close(inOldPut)
							<-releaseOld
						})
					}
				}
				gate.resume()
				workers.Add(1)
				go func() { defer workers.Done(); q.Flush(machine, save) }()
				select {
				case <-inOldPut:
				case <-time.After(2 * time.Second):
					t.Fatal("resumed Codex inventory write did not start")
				}
				q.Remember(machine, newCfg, "")
				workers.Add(1)
				go func() { defer workers.Done(); q.Flush(machine, save) }()
				close(releaseOld)
			}
			done := make(chan struct{})
			go func() { workers.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Codex inventory writes did not finish")
			}
			store.mu.Lock()
			got := store.values[InventoryKey(machine)]
			store.mu.Unlock()
			if got.LegacyHome != "/new-home" {
				t.Fatalf("stored Codex inventory = %+v, want /new-home", got)
			}
		})
	}
}
