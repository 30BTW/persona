//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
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
	var was, now AdmissionSettings
	_ = json.Unmarshal([]byte(`{}`), &was)
	if err := json.Unmarshal([]byte(`{"max_swap_percent":90,"machines":{"laptop":{"max_swap_percent":70}}}`), &now); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(admissionline.ChangeCard(i18n.Lang("en"), was, now, ""), "\n")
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

func TestAdmissionSwapDarwinAllowed(t *testing.T) {
	for _, c := range []struct {
		name, osName                           string
		memTotal, memUsed, swapUsed, swapTotal int64
	}{
		{"36 GiB Mac normal dynamic swapfile", "darwin", 36 * gib, 295 * gib / 10, 6 * gib, 7 * gib},
		{"36 GiB Mac after swapfile shrink", "darwin", 36 * gib, 28 * gib, 35 * gib / 10, 4 * gib},
		{"36 GiB Mac moderate swap", "darwin", 36 * gib, 30 * gib, 9 * gib, 10 * gib},
		{"16 GiB Mac normal swap", "darwin", 16 * gib, 13 * gib, 24 * gib / 10, 3 * gib},
		{"16 GiB Mac just below 32% RAM", "darwin", 16 * gib, 13 * gib, 5 * gib, 6 * gib},
		{"64 GiB Mac normal swap", "darwin", 64 * gib, 52 * gib, 8 * gib, 9 * gib},
		{"uppercase Darwin OS", "Darwin", 36 * gib, 295 * gib / 10, 6 * gib, 7 * gib},
		{"macOS heavy swap with quarter RAM free", "darwin", 16 * gib, 12 * gib, 6 * gib, 6 * gib},
		{"macOS no swapfiles allocated", "darwin", 16 * gib, 13 * gib, 0, 0},
		{"macOS swapfile allocated but unused", "darwin", 16 * gib, 13 * gib, 0, gib},
		{"macOS swap reading out of range", "darwin", 16 * gib, 13 * gib, 7 * gib, 6 * gib},
		{"macOS negative swap reading", "darwin", 16 * gib, 13 * gib, -1, 6 * gib},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := admissionHub(t)
			healthyIdle(d)
			if c.memTotal-c.memUsed < 4*gib {
				pinAdmission(t, s, `{"min_memory_bytes":2147483648}`)
			}
			swapSampleOS(d, c.osName, c.memTotal, c.memUsed, c.swapUsed, c.swapTotal)
			task := admissionPlanTask("busy", machineFixed)
			if _, err := s.admitTaskStart(context.Background(), task); err != nil || task.Machine != "busy" {
				t.Fatalf("admit err=%v machine=%q", err, task.Machine)
			}
		})
	}
}

func TestAdmissionSwapDarwinDenied(t *testing.T) {
	for _, c := range []struct {
		name                                   string
		memTotal, memUsed, swapUsed, swapTotal int64
		useMachineOSFallback                   bool
	}{
		{"16 GiB Mac swapping hard (#16757)", 16 * gib, 13 * gib, 58 * gib / 10, 6 * gib, false},
		{"exact 32% RAM boundary", 25 * gib, 21 * gib, 8 * gib, 9 * gib, false},
		{"36 GiB Mac heavy swap despite fresh swapfile headroom", 36 * gib, 30 * gib, 12 * gib, 16 * gib, false},
		{"Machine.OS darwin fallback", 16 * gib, 13 * gib, 58 * gib / 10, 6 * gib, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, d := admissionHub(t)
			healthyIdle(d)
			if c.memTotal-c.memUsed < 4*gib {
				pinAdmission(t, s, `{"min_memory_bytes":2147483648}`)
			}
			osName := "darwin"
			if c.useMachineOSFallback {
				osName = ""
			}
			swapSampleOS(d, osName, c.memTotal, c.memUsed, c.swapUsed, c.swapTotal)
			if c.useMachineOSFallback {
				d.machines["busy"].OS = "darwin"
			}
			ctx := context.Background()
			task := admissionPlanTask("busy", machineFixed)
			_, err := s.admitTaskStart(ctx, task)
			want := swapMemoryRefusal(s, c.swapUsed, c.memTotal, c.memTotal-c.memUsed, admissionMaxSwapPercent)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			if task.Machine != "busy" || len(taskStartMachines(f)) != 0 {
				t.Fatalf("task=%+v starts=%v", task, taskStartMachines(f))
			}
			if got, ok := s.recommendMachine(ctx, "", nil); !ok || got.ID != "idle" {
				t.Fatalf("recommendation = %+v %v, want idle", got, ok)
			}
		})
	}
}

func TestAdmissionSwapLinuxFixedUnchanged(t *testing.T) {
	s, f, d := admissionHub(t)
	healthyIdle(d)
	swapSampleOS(d, "linux", 36*gib, 295*gib/10, 6*gib, 7*gib)
	ctx := context.Background()
	_, err := s.admitTaskStart(ctx, admissionPlanTask("busy", machineFixed))
	if want := swapRefusal(s, 85, 6*gib, 7*gib, 65*gib/10); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if starts := taskStartMachines(f); len(starts) != 0 {
		t.Fatalf("a refused start reached a node: %v", starts)
	}
	swapSampleOS(d, "linux", 36*gib, 295*gib/10, 55*gib/10, 7*gib)
	if _, err := s.admitTaskStart(ctx, admissionPlanTask("busy", machineFixed)); err != nil {
		t.Fatalf("Linux node below 80%% fixed swap was refused: %v", err)
	}
}

func TestAdmissionSwapDarwinSetting(t *testing.T) {
	for _, c := range []struct {
		name, setting      string
		memTotal, swapUsed int64
		maxSwap            float64
		refused            bool
	}{
		{"default refuses 5.8 GiB on 16 GiB Mac", `{"min_memory_bytes":2147483648}`, 16 * gib, 58 * gib / 10, 80, true},
		{"default allows 5.0 GiB on 16 GiB Mac", `{"min_memory_bytes":2147483648}`, 16 * gib, 5 * gib, 80, false},
		{"raised globally allows 5.8 GiB on 16 GiB Mac", `{"min_memory_bytes":2147483648,"max_swap_percent":95}`, 16 * gib, 58 * gib / 10, 95, false},
		{"lowered globally refuses 7.5 GiB on 36 GiB Mac", `{"max_swap_percent":50}`, 36 * gib, 75 * gib / 10, 50, true},
		{"lowered globally allows 6.0 GiB on 36 GiB Mac", `{"max_swap_percent":50}`, 36 * gib, 6 * gib, 50, false},
		{"per machine tighter beats global", `{"min_memory_bytes":2147483648,"max_swap_percent":95,"machines":{"busy":{"max_swap_percent":50}}}`, 16 * gib, 35 * gib / 10, 50, true},
		{"per machine looser beats global", `{"min_memory_bytes":2147483648,"max_swap_percent":50,"machines":{"busy":{"max_swap_percent":95}}}`, 16 * gib, 58 * gib / 10, 95, false},
		{"another machine entry ignored", `{"min_memory_bytes":2147483648,"machines":{"idle":{"max_swap_percent":95}}}`, 16 * gib, 58 * gib / 10, 80, true},
		{"above 100 keeps default", `{"min_memory_bytes":2147483648,"max_swap_percent":150}`, 16 * gib, 58 * gib / 10, 80, true},
		{"zero keeps default", `{"min_memory_bytes":2147483648,"max_swap_percent":0}`, 16 * gib, 58 * gib / 10, 80, true},
		{"negative keeps default", `{"min_memory_bytes":2147483648,"machines":{"busy":{"max_swap_percent":-5}}}`, 16 * gib, 58 * gib / 10, 80, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := admissionHub(t)
			healthyIdle(d)
			pinAdmission(t, s, c.setting)
			free := 3 * gib
			if c.memTotal >= 36*gib {
				free = 6 * gib
			}
			swapSampleOS(d, "darwin", c.memTotal, c.memTotal-free, c.swapUsed, c.swapUsed+gib)
			_, err := s.admitTaskStart(context.Background(), admissionPlanTask("busy", machineFixed))
			if c.refused != (err != nil) || (err != nil && !strings.Contains(err.Error(), swapMemoryRefusal(s, c.swapUsed, c.memTotal, free, c.maxSwap))) {
				t.Fatalf("refused=%v want=%v err=%v", err != nil, c.refused, err)
			}
		})
	}
}

func TestAdmissionDarwinLoadAndMemoryDefaults(t *testing.T) {
	ctx := context.Background()
	s, _, d := admissionHub(t)
	setOS := func(id, osName string) { d.machines[id] = admissionMachine(8); d.machines[id].System.OS = osName }
	check := func(wantSub string) {
		t.Helper()
		_, err := s.admitTaskStart(ctx, admissionPlanTask("busy", machineFixed))
		if (wantSub == "") != (err == nil) || wantSub != "" && !strings.Contains(err.Error(), wantSub) {
			t.Fatalf("err = %v, want %q", err, wantSub)
		}
	}
	setOS("busy", "darwin")
	d.samples["busy"] = admissionSample(80.0, 16*gib, 12*gib, 1)
	check("")
	d.machines["busy"] = admissionMachine(8)
	d.machines["busy"].OS = "darwin"
	check("")
	for _, osName := range []string{"linux", ""} {
		setOS("busy", osName)
		check("80.0")
	}
	setOS("busy", "darwin")
	setOS("idle", "darwin")
	d.samples["busy"], d.samples["idle"] = admissionSample(80.0, 16*gib, 8*gib, 1), admissionSample(2.0, 16*gib, 8*gib, 1)
	if got, ok := s.recommendMachine(ctx, "", nil); !ok || got.ID != "idle" {
		t.Fatalf("darwin load tie-breaker = %+v (%v), want idle", got, ok)
	}
	d.samples["busy"] = admissionSample(1.0, 16*gib, 125*gib/10, 1) // 3.5 GiB free
	check("4.0 GiB")
	pinAdmission(t, s, `{"machines":{"busy":{"min_memory_bytes":2147483648}}}`)
	check("")
	pinAdmission(t, s, `{}`)
	for _, osName := range []string{"linux", "windows", ""} {
		setOS("busy", osName)
		check("")
	}
	setOS("busy", "darwin")
	d.samples["busy"] = nil
	check(admissionText(s, "admission_no_metrics", nil))
}
