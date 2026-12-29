package codexapptest

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// CheckStartTiming exercises the actual subprocess and wire. A thread is not a
// delivered input, even if the app-server opened it and recorded the request.
func CheckStartTiming(t *testing.T, setup func(*testing.T) (*log.Logger, string, func(context.Context) error)) {
	t.Helper()
	for _, tc := range []struct{ name, reject string }{
		{"delivered", ""}, {"open refused", "thread-start"}, {"turn refused", "turn-start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_FAKE_CODEX_LAZY", "1") // record every RPC, including retries
			logger, trace, send := setup(t)
			if tc.reject != "" {
				RejectMethod(t, trace, tc.reject)
			}
			ctx := t.Context()
			var relay *telemetry.Run
			if tc.reject == "" {
				// Cover the inherited send clock and the actual in-process span relay.
				// The refused sends exercise a direct assistant.send with no timing.
				t.Setenv("OTEL_SDK_DISABLED", "true") // no external collectors
				relay = telemetry.StartNode("test", nil, t.Logf)
				if relay == nil {
					t.Fatal("no node relay")
				}
				if _, err := telemetry.TakeRelayed(ctx, nil); err != nil {
					relay.Stop()
					t.Fatal(err)
				}
				const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
				ctx = telemetry.WithNodeSend(ctx, telemetry.BeginNodeSend(logger.Printf, proto.SendTraceID("timing-test"), parent))
			}
			var lines strings.Builder
			err := func() error {
				if relay != nil {
					defer relay.Stop()
				}
				defer logger.SetOutput(logger.Writer())
				logger.SetOutput(&lines)
				return send(ctx)
			}()
			if (err != nil) != (tc.reject != "") {
				t.Fatalf("send error = %v, rejection = %q", err, tc.reject)
			}
			methods, err := os.ReadFile(filepath.Join(trace, "methods"))
			if err != nil {
				t.Fatal(err)
			}
			wantTurns := 1
			if tc.reject == "thread-start" {
				wantTurns = 0
			}
			if strings.Count(string(methods), "turn/start\n") != wantTurns {
				t.Fatalf("expected %d turns, got %s", wantTurns, methods)
			}
			want := []string{"preflight_done", "codex_runner_requested", "codex_runner_started", "codex_initialized", "codex_thread_requested"}
			if tc.reject == "thread-start" {
				want = append(want, "codex_handshake_failed")
			} else {
				want = append(want, "codex_thread_opened", "codex_registered", "codex_handshake", "codex_spawn_ready",
					"lifecycle_locked", "context_received", "codex_turn_sent")
				if tc.reject == "" {
					want = append(want, "codex_input_accepted", "codex_list_wait", "codex_list_wait_done")
				}
			}
			times := checkMarks(t, lines.String(), want)
			if relay != nil {
				got, err := telemetry.TakeRelayed(ctx, nil)
				if err != nil || len(got.Spans) != 1 || got.Spans[0].Name != "message.node" {
					t.Fatalf("want one node send span, got %d (%v)", len(got.Spans), err)
				}
				for _, phase := range want {
					if ms, ok := got.Spans[0].Ints["persona.node.t."+phase]; !ok || ms != times[phase] {
						t.Errorf("span %s = %d (present=%t), log = %d", phase, ms, ok, times[phase])
					}
				}
			}
		})
	}
}

func checkMarks(t *testing.T, logs string, want []string) map[string]int64 {
	t.Helper()
	pattern := regexp.MustCompile("^send_timing trace=([a-f0-9]{16}) phase=([a-z_]+) elapsed_ms=([0-9]+) ok=(true|false)$")
	times := make(map[string]int64)
	var phases []string
	var last int
	for line := range strings.SplitSeq(logs, "\n") {
		if !strings.HasPrefix(line, "send_timing ") {
			continue
		}
		m := pattern.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("unexpected timing fields: %q", line)
		}
		elapsed, err := strconv.Atoi(m[3])
		if err != nil || elapsed < last || m[1] != proto.SendTraceID("timing-test") {
			t.Fatalf("send clock or trace changed: %q", line)
		}
		last = elapsed
		phase := m[2]
		if strings.HasPrefix(phase, "codex_") || phase == "input_written" || phase == "preflight_done" || phase == "lifecycle_locked" || phase == "context_received" {
			if m[4] == "false" {
				phase += "_failed"
			}
			phases = append(phases, phase)
			times[phase] = int64(elapsed)
		}
	}
	if !slices.Equal(phases, want) {
		t.Fatalf("got %v, want %v", phases, want)
	}
	return times
}

// ClearTrace removes the fake server frames between sends.
func ClearTrace(t *testing.T, trace string) {
	t.Helper()
	entries, err := os.ReadDir(trace)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(trace, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

// RejectMethod makes the fake reject a request by preventing the frame write.
func RejectMethod(t *testing.T, trace, method string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(trace, method), 0o700); err != nil {
		t.Fatal(err)
	}
}
