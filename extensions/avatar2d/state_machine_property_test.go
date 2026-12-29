package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	lk "github.com/livekit/server-sdk-go/v2"
	"golang.org/x/time/rate"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/listen"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// TestServiceStateMachineProperty drives the history persistence, busy
// reporter and session command queue state machines with seeded bounded
// sequences and checks their invariants after every step. Coverage counters
// prove each transition family actually ran.
func TestServiceStateMachineProperty(t *testing.T) {
	const (
		seeds = 16
		steps = 20
	)
	var (
		historyRecords, historyReloads, historyTrimmed        int
		busyUp, busyDown, busyZero, busyPositive, busyRetries int
		sessionAccepted, sessionUnknown, sessionVariants      int
		sessionAnchored, sessionInterrupts, sessionFrames     int
		sessionBusyRejects, sessionEnded                      int
	)
	shared := &service{app: &app{ctx: t.Context(), data: t.TempDir()}}
	propPack := &rig.Pack{
		W: 160, H: 240,
		Spec: rig.Doc{
			"id":       "prop",
			"size":     []any{160, 240},
			"variants": []any{rig.Doc{"id": "base", "label": "Base", "base": "base.png"}},
			"parts": rig.Doc{
				"eyes": []any{rig.Doc{
					"name": "eyes", "rect": []any{10, 20, 40, 20},
					"states": rig.Doc{"open": "eyes/open.png", "half": "eyes/half.png", "closed": "eyes/closed.png"},
				}},
				"mouth": rig.Doc{
					"rect": []any{60, 120, 40, 20},
					"shapes": rig.Doc{
						"X": "mouth/X.png", "A": "mouth/A.png", "I": "mouth/I.png",
						"U": "mouth/U.png", "E": "mouth/E.png", "O": "mouth/O.png",
					},
				},
				"overlays": rig.Doc{},
			},
			"rig": rig.Doc{
				"regions":   rig.Doc{"head": rig.Doc{"ellipse": []any{80, 100, 50, 50}}},
				"deformers": rig.Doc{},
			},
			"expressions": rig.Doc{},
			"idle":        rig.Doc{},
			"listen":      rig.Doc{"temperament": "quiet", "react": 0.5, "intensity_max": 0.45},
		},
	}
	baseView := &view{
		pack:        propPack,
		expressions: rig.Expressions(propPack),
		listen:      listen.Rules{React: 0.5, IntensityMax: 0.45},
		posters:     []poster{{etag: `"prop"`}},
	}
	variantIDs := make([]string, 0)
	for _, v := range baseView.pack.Variants() {
		variantIDs = append(variantIDs, v["id"].(string))
	}
	expressions := []string{"nod", "tilt", "blink", "thinking"}

	for seed := 0; seed < seeds; seed++ {
		rng := rand.New(rand.NewSource(20261229 + int64(seed)*7919))

		// -- history persistence -------------------------------------------
		histData := t.TempDir()
		histApp := &app{ctx: t.Context(), data: histData}
		histSvc := &service{app: histApp, calls: map[string]*session{}, started: time.Now()}
		if seed == 0 {
			statsDir := filepath.Join(histData, "stats")
			if err := os.MkdirAll(statsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			line, err := json.Marshal(Doc{"pad": strings.Repeat("x", 171185)})
			if err != nil {
				t.Fatal(err)
			}
			var fixture strings.Builder
			fixture.WriteString("{}\n")
			for i := 0; i < testHistoryKeep-1; i++ {
				fixture.Write(line)
				fixture.WriteByte('\n')
			}
			if fixture.Len() > testHistoryMaxBytes {
				t.Fatalf("seed fixture %d exceeds cap %d", fixture.Len(), testHistoryMaxBytes)
			}
			if err := os.WriteFile(filepath.Join(statsDir, "calls.jsonl"), []byte(fixture.String()), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		histSvc.readHistory()
		lastSeq := float64(-1)
		for step := 0; step < steps; step++ {
			if seed == 0 && step == 0 {
				histSvc.record(Doc{"seq": float64(0), "call": "trim", "end": "ended"})
				lastSeq = 0
				if got := len(histSvc.history(testHistoryKeep)); got > 0 && got < testHistoryKeep {
					historyTrimmed++
				}
			} else {
				lastSeq = float64(seed*steps + step + 1)
				histSvc.record(Doc{
					"seq":  lastSeq,
					"call": strings.Repeat("c", 6+step),
					"end":  "ended",
					"pad":  strings.Repeat("p", rng.Intn(512)),
				})
			}
			historyRecords++
			path := filepath.Join(histData, "stats", "calls.jsonl")
			if st, err := os.Stat(path); err != nil {
				t.Fatalf("seed %d step %d: stat history: %v", seed, step, err)
			} else if st.Size() > testHistoryMaxBytes {
				t.Fatalf("seed %d step %d: history file %d over cap %d", seed, step, st.Size(), testHistoryMaxBytes)
			}
			got := histSvc.history(testHistoryKeep + 5)
			if len(got) > testHistoryKeep || len(got) == 0 || got[0]["seq"] != lastSeq {
				t.Fatalf("seed %d step %d: history = %d entries, newest %v want %v", seed, step, len(got), got[0]["seq"], lastSeq)
			}
			if step%7 == 6 {
				fresh := &service{app: histApp}
				fresh.readHistory()
				reloaded := fresh.history(testHistoryKeep)
				if len(reloaded) == 0 || reloaded[0]["seq"] != lastSeq {
					t.Fatalf("seed %d step %d: reload lost newest call: %v", seed, step, reloaded)
				}
				if len(reloaded) > testHistoryKeep {
					t.Fatalf("seed %d step %d: reload has %d entries", seed, step, len(reloaded))
				}
				historyReloads++
			}
		}

		// -- busy reporter ------------------------------------------------
		b := newBusy()
		ctx, cancel := context.WithCancel(t.Context())
		reports := make(chan int, 64)
		go b.run(ctx, func(n int) error {
			reports <- n
			return nil
		})
		count := 0
		for step := 0; step < steps; step++ {
			delta := 1
			if rng.Intn(2) == 0 {
				delta = -1
			}
			if count+delta < 0 || count+delta > 8 {
				delta = -delta
			}
			b.add(int64(delta))
			count += delta
			if delta > 0 {
				busyUp++
			} else {
				busyDown++
			}
			deadline := time.After(10 * time.Second)
			matched := false
			for !matched {
				select {
				case n := <-reports:
					if n < 0 || n > 8 {
						t.Fatalf("seed %d step %d: busy reported %d", seed, step, n)
					}
					if n == 0 {
						busyZero++
					} else {
						busyPositive++
					}
					matched = n == count
				case <-deadline:
					t.Fatalf("seed %d step %d: no busy report for %d", seed, step, count)
				}
			}
		}
		cancel()
		if seed == 0 {
			failFirst := true
			b2 := newBusy()
			ctx2, cancel2 := context.WithCancel(t.Context())
			retryReports := make(chan int, 4)
			go b2.run(ctx2, func(n int) error {
				retryReports <- n
				if failFirst {
					failFirst = false
					return errors.New("hub busy")
				}
				return nil
			})
			b2.add(1)
			select {
			case <-retryReports:
			case <-time.After(10 * time.Second):
				t.Fatal("no initial busy report")
			}
			b2.add(0)
			select {
			case n := <-retryReports:
				if n != 1 {
					t.Fatalf("retried busy report = %d, want 1", n)
				}
				busyRetries++
			case <-time.After(10 * time.Second):
				t.Fatal("no retried busy report")
			}
			cancel2()
		}

		// -- session command queue ----------------------------------------
		sctx, scancel := context.WithCancel(t.Context())
		sender := "speaker"
		s := &session{
			ctx: sctx, cancel: scancel, stats: &shared.stats, started: time.Now(),
			limiter: rate.NewLimiter(1000, 1000), swaps: make(chan change, 1),
			onVariant: func(*view, int) {},
		}
		s.current.Store(baseView)
		s.agent.Store(&sender)
		p := newPlayer(s, func(string, string) {})
		// One deterministic reply start and end per seed exercises the
		// playback_finished transition before the randomized steps.
		s.mu.Lock()
		s.queue = []*segment{{pcm: make([]int16, samples), changed: time.Now()}}
		s.mu.Unlock()
		p.frame()
		if !p.active {
			t.Fatalf("seed %d: reply did not start", seed)
		}
		s.mu.Lock()
		s.queue[0].end = true
		s.queue[0].closedAt = time.Now().Add(-time.Second)
		s.mu.Unlock()
		p.frame()
		if p.active {
			t.Fatalf("seed %d: reply did not end", seed)
		}
		sessionFrames += 2
		sessionEnded++
		for step := 0; step < steps; step++ {
			anchor := rng.Intn(2) == 0
			switch rng.Intn(7) {
			case 0, 1, 2:
				name := expressions[rng.Intn(len(expressions))]
				if rng.Intn(8) == 0 {
					name = "missing_expression"
				}
				res := s.control(command{Name: name, Intensity: 0.5, Duration: 800, Transition: 400}, anchor)
				if res["ok"] == true {
					sessionAccepted++
					if anchor {
						sessionAnchored++
					}
				} else if res["error"] == "unknown_expression" {
					sessionUnknown++
				} else {
					t.Fatalf("seed %d step %d: control refused: %v", seed, step, res)
				}
			case 3:
				vid := variantIDs[rng.Intn(len(variantIDs))]
				res := s.control(command{Variant: vid, Transition: 400}, anchor)
				if res["ok"] != true {
					t.Fatalf("seed %d step %d: variant refused: %v", seed, step, res)
				}
				sessionVariants++
			case 4:
				s.mu.Lock()
				if len(s.queue) < 16 {
					s.queue = append(s.queue, &segment{
						pcm: make([]int16, samples*(1+rng.Intn(3))), changed: time.Now(),
					})
				}
				s.mu.Unlock()
			case 5:
				if _, err := s.interrupt(lk.RpcInvocationData{CallerIdentity: sender}); err != nil {
					t.Fatalf("seed %d step %d: interrupt: %v", seed, step, err)
				}
				sessionInterrupts++
				s.mu.Lock()
				if len(s.queue) != 0 || len(s.pending) != 0 || !s.clear {
					s.mu.Unlock()
					t.Fatalf("seed %d step %d: interrupt left state behind", seed, step)
				}
				s.mu.Unlock()
			case 6:
				if step%10 == 9 {
					for s.push(false, command{Name: "nod", Intensity: 0.4}) {
					}
					if s.control(command{Name: "nod", Intensity: 0.4}, false)["error"] != "busy" {
						t.Fatalf("seed %d step %d: full queue accepted a command", seed, step)
					}
					sessionBusyRejects++
					s.mu.Lock()
					s.pending = nil
					s.mu.Unlock()
				} else {
					s.mu.Lock()
					if len(s.queue) > 0 {
						s.queue[0].end = true
						s.queue[0].closedAt = time.Now().Add(-time.Second)
					}
					s.mu.Unlock()
					p.frame()
					sessionFrames++
					if s.clear {
						t.Fatalf("seed %d step %d: frame did not consume clear", seed, step)
					}
				}
			}
			s.mu.Lock()
			pending := len(s.pending)
			queueLen := len(s.queue)
			controls := 0
			for _, q := range s.queue {
				controls = max(controls, len(q.controls))
			}
			s.mu.Unlock()
			if pending > 128 || controls > 128 || queueLen > 16 {
				t.Fatalf("seed %d step %d: bounds exceeded pending=%d controls=%d queue=%d", seed, step, pending, controls, queueLen)
			}
		}
		scancel()
	}

	if historyRecords < 16*steps/2 || historyReloads < seeds || historyTrimmed == 0 {
		t.Fatalf("history coverage too thin: records=%d reloads=%d trimmed=%d",
			historyRecords, historyReloads, historyTrimmed)
	}
	if busyUp == 0 || busyDown == 0 || busyZero == 0 || busyPositive == 0 || busyRetries == 0 {
		t.Fatalf("busy coverage too thin: up=%d down=%d zero=%d positive=%d retries=%d",
			busyUp, busyDown, busyZero, busyPositive, busyRetries)
	}
	if sessionAccepted == 0 || sessionUnknown == 0 || sessionVariants == 0 || sessionAnchored == 0 ||
		sessionInterrupts == 0 || sessionFrames == 0 || sessionBusyRejects == 0 || sessionEnded == 0 {
		t.Fatalf("session coverage too thin: accepted=%d unknown=%d variants=%d anchored=%d interrupts=%d frames=%d busy=%d ended=%d",
			sessionAccepted, sessionUnknown, sessionVariants, sessionAnchored, sessionInterrupts, sessionFrames, sessionBusyRejects, sessionEnded)
	}
}
