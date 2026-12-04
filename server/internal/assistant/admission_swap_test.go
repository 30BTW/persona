//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// swapSample is a healthy 8-core reading (light load, two working sessions) with memUsed of 16 GiB in use and the swap
// figures given, so only the swap line can refuse it.
func swapSample(d *resourceDevs, memUsed, swapUsed, swapTotal int64) {
	d.machines["busy"] = admissionMachine(8)
	s := admissionSample(1.0, 16*gib, memUsed, 2)
	s.SwapUsed, s.SwapTotal = swapUsed, swapTotal
	d.samples["busy"] = s
}

// pinAdmission replaces the cached assistant.admission setting with raw, written as the owner would write it.
func pinAdmission(t *testing.T, s *Service, raw string) {
	t.Helper()
	var cfg AdmissionSettings
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	s.admission.cached, s.admission.at = &cfg, time.Now()
}

func swapRefusal(s *Service, percent int, used, total, available int64) string {
	return admissionText(s, "admission_swap", i18n.Args{"percent": percent, "used": humanBytes(used),
		"total": humanBytes(total), "available": humanBytes(available)})
}

// Swap nearly full while memory is tight refuses the start and says why; the memory line alone would let it through
// (3 GiB available is above the 2 GiB line), which is how a 16 GB Mac kept admitting Agents while it swapped (#16757).
func TestAdmissionSwapDenied(t *testing.T) {
	s, f, d := admissionHub(t)
	healthyIdle(d)
	swapSample(d, 13*gib, 58*gib/10, 6*gib)
	ctx := context.Background()

	task := admissionPlanTask("busy", machineFixed)
	_, err := s.admitTaskStart(ctx, task)
	if err == nil {
		t.Fatal("a computer with swap 96% used and 3 GiB free was admitted")
	}
	if want := swapRefusal(s, 96, 58*gib/10, 6*gib, 3*gib); !strings.Contains(err.Error(), want) {
		t.Fatalf("want a swap refusal %q, got %q", want, err.Error())
	}
	if task.Machine != "busy" {
		t.Fatalf("a fixed task must not move: %+v", task)
	}
	if starts := taskStartMachines(f); len(starts) != 0 {
		t.Fatalf("a refused start reached a node: %v", starts)
	}
	// The recommendation reads the same line: the swapping computer is never the one recommended.
	if got, ok := s.recommendMachine(ctx, "", nil); !ok || got.ID != "idle" {
		t.Fatalf("recommendation = %+v %v, want idle", got, ok)
	}
}

// Below the line, with stale swap but plenty of free memory, and with no swap reading at all, the line never refuses.
func TestAdmissionSwapAllowed(t *testing.T) {
	for _, c := range []struct {
		name                         string
		memUsed, swapUsed, swapTotal int64
	}{
		{"swap below the line", 13 * gib, 4 * gib, 6 * gib},         // 66%
		{"swap just below the line", 13 * gib, 79 * gib / 100, gib}, // 79%
		{"stale swap, memory free", 6 * gib, 6 * gib, 6 * gib},      // 100% swap, 10 GiB free
		{"a quarter free is enough", 12 * gib, 6 * gib, 6 * gib},    // 4 GiB of 16 available
		{"no swap configured", 13 * gib, 0, 0},                      // Linux without swap
		{"no swap reading", 13 * gib, 5 * gib, 0},                   // total unreadable
		{"swap reading out of range", 13 * gib, 7 * gib, 6 * gib},   // used above total
		{"negative swap reading", 13 * gib, -1, 6 * gib},            // garbage
		{"swap configured but unused", 13 * gib, 0, 6 * gib},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := admissionHub(t)
			healthyIdle(d)
			swapSample(d, c.memUsed, c.swapUsed, c.swapTotal)
			task := admissionPlanTask("busy", machineFixed)
			if _, err := s.admitTaskStart(context.Background(), task); err != nil {
				t.Fatalf("admitted start refused: %v", err)
			}
			if task.Machine != "busy" {
				t.Fatalf("an admitted task moved to %q", task.Machine)
			}
		})
	}
}

// max_swap_percent is adjustable for every computer and per computer, and a value out of (0, 100] keeps the default,
// as every other line of the setting does.
func TestAdmissionSwapSetting(t *testing.T) {
	for _, c := range []struct {
		name, setting string
		swapUsed      int64 // of 10 GiB
		refused       bool
	}{
		{"default refuses at 80%", `{}`, 8 * gib, true},
		{"default allows 70%", `{}`, 7 * gib, false},
		{"raised for every computer", `{"max_swap_percent":95}`, 9 * gib, false},
		{"lowered for every computer", `{"max_swap_percent":50}`, 6 * gib, true},
		{"per computer wins", `{"max_swap_percent":95,"machines":{"busy":{"max_swap_percent":50}}}`, 6 * gib, true},
		{"per computer raised", `{"machines":{"busy":{"max_swap_percent":100}}}`, 9 * gib, false},
		{"another computer's entry does not apply", `{"machines":{"idle":{"max_swap_percent":99}}}`, 9 * gib, true},
		{"above 100 keeps the default", `{"max_swap_percent":150}`, 8 * gib, true},
		{"zero keeps the default", `{"max_swap_percent":0}`, 8 * gib, true},
		{"negative keeps the default", `{"machines":{"busy":{"max_swap_percent":-5}}}`, 8 * gib, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := admissionHub(t)
			healthyIdle(d)
			pinAdmission(t, s, c.setting)
			swapSample(d, 13*gib, c.swapUsed, 10*gib)
			_, err := s.admitTaskStart(context.Background(), admissionPlanTask("busy", machineFixed))
			if c.refused != (err != nil) {
				t.Fatalf("refused=%v, want %v (err %v)", err != nil, c.refused, err)
			}
			if err != nil && !strings.Contains(err.Error(), admissionText(s, "admission_swap", i18n.Args{
				"percent": int(c.swapUsed * 100 / (10 * gib)), "used": humanBytes(c.swapUsed),
				"total": humanBytes(10 * gib), "available": humanBytes(3 * gib)})) {
				t.Fatalf("want a swap refusal, got %v", err)
			}
		})
	}
}

// The approval card names the swap line when the setting changes it, for every computer and for one computer.
func TestAdmissionChangeCardSwapLine(t *testing.T) {
	got := admissionCardFor(t, i18n.Lang("en"), `{}`,
		`{"max_swap_percent":90,"machines":{"laptop":{"max_swap_percent":70}}}`, "")
	want := []string{
		"Execution Agent admission gate:",
		"- Swap in use that stops new Agents, every computer: 80% (default) → 90%",
		"- Swap in use that stops new Agents, laptop: 80% (default) → 70%",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("card:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func swapMemoryRefusal(s *Service, used, memTotal, available int64, maxSwap float64) string {
	limit := int64(math.Round(float64(memTotal) * admissionDarwinSwapBudgetNum * maxSwap / (100 * admissionDarwinSwapBudgetDen)))
	return admissionText(s, "admission_swap_memory", i18n.Args{
		"used":      humanBytes(used),
		"percent":   int(used * 100 / memTotal),
		"memory":    humanBytes(memTotal),
		"limit":     humanBytes(limit),
		"available": humanBytes(available),
	})
}

// On macOS, vm.swapusage reports dynamically allocated 1 GiB swapfiles whose total stays right above used, so
// swap_used / swap_total routinely exceeds 80% under normal pressure and can even rise when swap is freed (#18742).
// Normal macOS swap usage, shrinking swapfiles, plenty of free RAM and missing/invalid swap readings must be allowed.
func TestAdmissionSwapDarwinAllowed(t *testing.T) {
	for _, c := range []struct {
		name                                   string
		osName                                 string
		memTotal, memUsed, swapUsed, swapTotal int64
	}{
		// 36 GiB Mac with 6.5 GiB available (< 9 GiB) and 6.0 / 7.0 GiB swap (85.7% of dynamic swapfile, 16.7% of RAM).
		{"36 GiB Mac normal dynamic swapfile", "darwin", 36 * gib, 295 * gib / 10, 6 * gib, 7 * gib},
		// Same Mac after freeing memory: swap drops to 3.5 GiB, macOS shrinks total to 4.0 GiB (87.5%!), 9.7% of RAM.
		{"36 GiB Mac after swapfile shrink", "darwin", 36 * gib, 28 * gib, 35 * gib / 10, 4 * gib},
		// 36 GiB Mac moderate-heavy dev load: 9.0 / 10.0 GiB (90% of swapfile, 25% of RAM < 32%).
		{"36 GiB Mac moderate swap", "darwin", 36 * gib, 30 * gib, 9 * gib, 10 * gib},
		// 16 GiB Mac normal (#16913 reference): 2.4 GiB used even after macOS reclaims down to 3.0 GiB (80%).
		{"16 GiB Mac normal swap", "darwin", 16 * gib, 13 * gib, 24 * gib / 10, 3 * gib},
		// 16 GiB Mac just below the 32% RAM line (5.0 GiB = 31.25% of 16 GiB, 83.3% of 6 GiB swapfile).
		{"16 GiB Mac just below 32% RAM", "darwin", 16 * gib, 13 * gib, 5 * gib, 6 * gib},
		// 64 GiB Mac normal swap: 8.0 / 9.0 GiB (88.9% of swapfile, 12.5% of RAM).
		{"64 GiB Mac normal swap", "darwin", 64 * gib, 52 * gib, 8 * gib, 9 * gib},
		// Case-insensitive OS normalization.
		{"uppercase Darwin OS", "Darwin", 36 * gib, 295 * gib / 10, 6 * gib, 7 * gib},
		// Heavy swap on macOS with a quarter of RAM free (stale swap after builds exit) is allowed.
		{"macOS heavy swap with quarter RAM free", "darwin", 16 * gib, 12 * gib, 6 * gib, 6 * gib},
		// Freshly booted Mac with no swapfiles allocated yet, or unreadable / out-of-range swap readings.
		{"macOS no swapfiles allocated", "darwin", 16 * gib, 13 * gib, 0, 0},
		{"macOS swapfile allocated but unused", "darwin", 16 * gib, 13 * gib, 0, gib},
		{"macOS swap reading out of range", "darwin", 16 * gib, 13 * gib, 7 * gib, 6 * gib},
		{"macOS negative swap reading", "darwin", 16 * gib, 13 * gib, -1, 6 * gib},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := admissionHub(t)
			healthyIdle(d)
			swapSampleOS(d, c.osName, c.memTotal, c.memUsed, c.swapUsed, c.swapTotal)
			task := admissionPlanTask("busy", machineFixed)
			if _, err := s.admitTaskStart(context.Background(), task); err != nil {
				t.Fatalf("healthy macOS start refused: %v", err)
			}
			if task.Machine != "busy" {
				t.Fatalf("an admitted task moved to %q", task.Machine)
			}
		})
	}
}

// Heavy swapping on macOS (at or above 32% of physical RAM with under a quarter of RAM free) is still refused,
// preserving #16757's protection for a 16 GiB Mac and catching heavy swapping on larger Macs even right after macOS
// allocates fresh swapfile headroom.
func TestAdmissionSwapDarwinDenied(t *testing.T) {
	for _, c := range []struct {
		name                                   string
		memTotal, memUsed, swapUsed, swapTotal int64
		useMachineOSFallback                   bool
	}{
		// #16757 incident: 16 GiB Mac with 5.8 GiB swap (36% of RAM >= 5.1 GiB limit) and 3.0 GiB free.
		{"16 GiB Mac swapping hard (#16757)", 16 * gib, 13 * gib, 58 * gib / 10, 6 * gib, false},
		// Exact boundary: 25 GiB Mac with 8.0 GiB swap (exact 32% of RAM, 0 float drift).
		{"exact 32% RAM boundary", 25 * gib, 21 * gib, 8 * gib, 9 * gib, false},
		// 36 GiB Mac heavily swapping right after macOS expands swapTotal to 16 GiB (only 75% of swapTotal, yet 33% of RAM).
		{"36 GiB Mac heavy swap despite fresh swapfile headroom", 36 * gib, 30 * gib, 12 * gib, 16 * gib, false},
		// Fallback to Machine.OS when System.OS is empty.
		{"Machine.OS darwin fallback", 16 * gib, 13 * gib, 58 * gib / 10, 6 * gib, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, d := admissionHub(t)
			healthyIdle(d)
			if c.useMachineOSFallback {
				swapSampleOS(d, "", c.memTotal, c.memUsed, c.swapUsed, c.swapTotal)
				d.machines["busy"].OS = "darwin"
			} else {
				swapSampleOS(d, "darwin", c.memTotal, c.memUsed, c.swapUsed, c.swapTotal)
			}
			ctx := context.Background()

			task := admissionPlanTask("busy", machineFixed)
			_, err := s.admitTaskStart(ctx, task)
			if err == nil {
				t.Fatalf("heavily swapping macOS node was admitted")
			}
			want := swapMemoryRefusal(s, c.swapUsed, c.memTotal, c.memTotal-c.memUsed, admissionMaxSwapPercent)
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("want macOS swap refusal %q, got %q", want, err.Error())
			}
			if task.Machine != "busy" {
				t.Fatalf("a fixed task must not move: %+v", task)
			}
			if starts := taskStartMachines(f); len(starts) != 0 {
				t.Fatalf("a refused start reached a node: %v", starts)
			}
			if got, ok := s.recommendMachine(ctx, "", nil); !ok || got.ID != "idle" {
				t.Fatalf("recommendation = %+v %v, want idle", got, ok)
			}
		})
	}
}

// On Linux (fixed swap partition/file), swap_used / swap_total semantics from #16757 remain unchanged: the same
// 6.0 / 7.0 GiB (85.7%) reading on a 36 GiB Linux machine IS refused because 7.0 GiB is a real configured limit.
func TestAdmissionSwapLinuxFixedUnchanged(t *testing.T) {
	s, f, d := admissionHub(t)
	healthyIdle(d)
	swapSampleOS(d, "linux", 36*gib, 295*gib/10, 6*gib, 7*gib)
	ctx := context.Background()

	task := admissionPlanTask("busy", machineFixed)
	_, err := s.admitTaskStart(ctx, task)
	if err == nil {
		t.Fatal("Linux node with 85% fixed swap used and <25% RAM free was admitted")
	}
	if want := swapRefusal(s, 85, 6*gib, 7*gib, 65*gib/10); !strings.Contains(err.Error(), want) {
		t.Fatalf("want fixed-swap refusal %q, got %q", want, err.Error())
	}
	if starts := taskStartMachines(f); len(starts) != 0 {
		t.Fatalf("a refused start reached a node: %v", starts)
	}
	// Below 80% on Linux (5.5 / 7.0 GiB = 78.5%) is allowed.
	swapSampleOS(d, "linux", 36*gib, 295*gib/10, 55*gib/10, 7*gib)
	if _, err := s.admitTaskStart(ctx, admissionPlanTask("busy", machineFixed)); err != nil {
		t.Fatalf("Linux node below 80%% fixed swap was refused: %v", err)
	}
}

// Global and per-machine max_swap_percent overrides scale the macOS swap budget monotonically, and out-of-range
// values keep the default 80% (32% of RAM).
func TestAdmissionSwapDarwinSetting(t *testing.T) {
	for _, c := range []struct {
		name, setting string
		memTotal      int64
		swapUsed      int64
		maxSwap       float64 // expected effective maxSwap for refusal check
		refused       bool
	}{
		// 16 GiB Mac: default 80% -> 32% RAM (5.12 GiB).
		{"default refuses 5.8 GiB on 16 GiB Mac", `{}`, 16 * gib, 58 * gib / 10, 80, true},
		{"default allows 5.0 GiB on 16 GiB Mac", `{}`, 16 * gib, 5 * gib, 80, false},
		// Global raise to 95% -> 38% RAM (6.08 GiB on 16 GiB Mac) allows 5.8 GiB.
		{"raised globally allows 5.8 GiB on 16 GiB Mac", `{"max_swap_percent":95}`, 16 * gib, 58 * gib / 10, 95, false},
		// Global lower to 50% -> 20% RAM (7.2 GiB on 36 GiB Mac) refuses 7.5 GiB, allows 6.0 GiB.
		{"lowered globally refuses 7.5 GiB on 36 GiB Mac", `{"max_swap_percent":50}`, 36 * gib, 75 * gib / 10, 50, true},
		{"lowered globally allows 6.0 GiB on 36 GiB Mac", `{"max_swap_percent":50}`, 36 * gib, 6 * gib, 50, false},
		// Per-machine override beats global (tightening and loosening).
		{"per machine tighter beats global", `{"max_swap_percent":95,"machines":{"busy":{"max_swap_percent":50}}}`, 16 * gib, 35 * gib / 10, 50, true},
		{"per machine looser beats global", `{"max_swap_percent":50,"machines":{"busy":{"max_swap_percent":95}}}`, 16 * gib, 58 * gib / 10, 95, false},
		// Another machine's entry does not apply.
		{"another machine entry ignored", `{"machines":{"idle":{"max_swap_percent":95}}}`, 16 * gib, 58 * gib / 10, 80, true},
		// Out-of-range values fall back to default 80% (32% RAM).
		{"above 100 keeps default", `{"max_swap_percent":150}`, 16 * gib, 58 * gib / 10, 80, true},
		{"zero keeps default", `{"max_swap_percent":0}`, 16 * gib, 58 * gib / 10, 80, true},
		{"negative keeps default", `{"machines":{"busy":{"max_swap_percent":-5}}}`, 16 * gib, 58 * gib / 10, 80, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := admissionHub(t)
			healthyIdle(d)
			pinAdmission(t, s, c.setting)
			memUsed := c.memTotal - 3*gib
			swapSampleOS(d, "darwin", c.memTotal, memUsed, c.swapUsed, c.swapUsed+gib)
			_, err := s.admitTaskStart(context.Background(), admissionPlanTask("busy", machineFixed))
			if c.refused != (err != nil) {
				t.Fatalf("refused=%v, want %v (err %v)", err != nil, c.refused, err)
			}
			if err != nil {
				want := swapMemoryRefusal(s, c.swapUsed, c.memTotal, 3*gib, c.maxSwap)
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("want macOS swap refusal %q, got %v", want, err)
				}
			}
		})
	}
}

// The macOS swap refusal renders cleanly in all three shipped locales with every placeholder expanded.
func TestAdmissionSwapMemoryLocalized(t *testing.T) {
	args := i18n.Args{
		"used":      "5.8 GiB",
		"percent":   36,
		"memory":    "16.0 GiB",
		"limit":     "5.1 GiB",
		"available": "3.0 GiB",
	}
	for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		got := i18n.T(lang, "assistant-tasks.admission_swap_memory", args)
		if got == "" || strings.ContainsAny(got, "{}") {
			t.Fatalf("locale %s rendered unexpanded or empty string: %q", lang, got)
		}
		for _, tok := range []string{"5.8 GiB", "36%", "16.0 GiB", "5.1 GiB", "3.0 GiB"} {
			if !strings.Contains(got, tok) {
				t.Fatalf("locale %s missing %q in %q", lang, tok, got)
			}
		}
	}
}
