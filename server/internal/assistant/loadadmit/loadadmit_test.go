package loadadmit

import (
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func ptr64(v int64) *int64 { return &v }

func baseInput(workload string) Input {
	return Input{
		osName: "linux", cores: 100, available: 1 << 40, totalMemory: 1 << 40,
		memoryFloor: -1, workload: workload,
	}
}

func TestBudgetForworkloads(t *testing.T) {
	cases := map[string]Budget{
		"light":    {memoryBytes: GiB, cpuCores: 0.5},
		"standard": {memoryBytes: 5 * GiB / 2, cpuCores: 1},
		"heavy":    {memoryBytes: 6 * GiB, cpuCores: 2},
		"":         {memoryBytes: 5 * GiB / 2, cpuCores: 1},
		"unknown":  {memoryBytes: 5 * GiB / 2, cpuCores: 1},
	}
	for name, want := range cases {
		got := BudgetFor(name)
		if got.MemoryBytes() != want.memoryBytes || got.CPUCores() != want.cpuCores {
			t.Errorf("%q budget = %+v, want %+v", name, got, want)
		}
	}
}

func TestSlotsMemoryCPUDiskBottlenecks(t *testing.T) {
	for _, workload := range []string{WorkloadLight, WorkloadStandard, WorkloadHeavy} {
		budget := BudgetFor(workload)
		t.Run(workload+"/memory", func(t *testing.T) {
			in := baseInput(workload)
			in.available = 3*budget.MemoryBytes() + GiB/2
			in.totalMemory = in.available
			got := Evaluate(in)
			if got.memorySlots != 3 || got.total != 3 || got.limitedBy != "memory" {
				t.Fatalf("memory result = %+v, want 3 memory-limited slots", got)
			}
		})
		t.Run(workload+"/cpu", func(t *testing.T) {
			in := baseInput(workload)
			in.cores, in.load1 = 8, ptr64Float(1)
			want := int(math.Floor(7 / budget.CPUCores()))
			got := Evaluate(in)
			if got.cpuSlots != want || got.total != want || got.limitedBy != "cpu" {
				t.Fatalf("cpu result = %+v, want %d cpu-limited slots", got, want)
			}
		})
		t.Run(workload+"/disk", func(t *testing.T) {
			in := baseInput(workload)
			in.diskFree = ptr64(35 * GiB)
			got := Evaluate(in)
			if got.diskSlots != 3 || got.total != 3 || got.limitedBy != "disk" {
				t.Fatalf("disk result = %+v, want 3 disk-limited slots", got)
			}
		})
	}
}

func ptr64Float(v float64) *float64 { return &v }

func TestMemoryFloorAndInFlightReservations(t *testing.T) {
	const available = int64(20 * GiB)
	floor := int64(2 * GiB)
	per := MemoryStandardBytes
	if got := MemorySlots(available, floor, 0, per); got != 7 {
		t.Fatalf("without reservations = %d, want 7", got)
	}
	if got := MemorySlots(available, floor, 5*GiB, per); got != 5 {
		t.Fatalf("with 5GiB reserved = %d, want 5", got)
	}
	if got := MemorySlots(available, floor, 100*GiB, per); got != 0 {
		t.Fatalf("over-reserved = %d, want 0", got)
	}
	in := baseInput(WorkloadStandard)
	in.available = available
	in.totalMemory = available
	in.memoryFloor = floor
	in.inFlightMemory = 5 * GiB
	if got := Slots(in); got != 5 {
		t.Fatalf("Slots with floor/reservation = %d, want 5", got)
	}
	in.reservedMemory = 5 * GiB // alias must not double count
	if got := Slots(in); got != 5 {
		t.Fatalf("aliased reservation double counted: %d", got)
	}
}

func TestReservationWindowAndLedger(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	starts := []Start{
		NewStart("a", WorkloadLight, now),
		NewStart("a", WorkloadStandard, now.Add(-119*time.Second)),
		NewStart("a", WorkloadHeavy, now.Add(-ReservationWindow)),
		NewStart("a", WorkloadHeavy, now.Add(-ReservationWindow-time.Second)),
		NewStart("a", WorkloadHeavy, now.Add(time.Second)),
	}
	want := MemoryLightBytes + MemoryStandardBytes + MemoryHeavyBytes
	if got := ReservationBytes(starts, now); got != want {
		t.Fatalf("ReservationBytes = %d, want %d", got, want)
	}
	var r Reservations
	r.Note("a", WorkloadStandard, now)
	r.Note("b", WorkloadHeavy, now)
	if got := r.Memory("a", now); got != MemoryStandardBytes {
		t.Fatalf("ledger a = %d, want %d", got, MemoryStandardBytes)
	}
	if got := r.Memory("a", now.Add(ReservationWindow+time.Second)); got != 0 {
		t.Fatalf("expired ledger a = %d, want 0", got)
	}
	r.Reset()
}

func TestSessionBudgetOverrideAndHeavyFloor(t *testing.T) {
	override := int64(3 * GiB)
	for _, workload := range []string{WorkloadLight, WorkloadStandard, ""} {
		if got := SessionBudget(workload, &override); got != override {
			t.Fatalf("SessionBudget(%q) = %d, want %d", workload, got, override)
		}
	}
	if got := SessionBudget(WorkloadHeavy, &override); got != MemoryHeavyBytes {
		t.Fatalf("heavy override below floor = %d, want %d", got, MemoryHeavyBytes)
	}
	larger := int64(8 * GiB)
	if got := SessionBudget(WorkloadHeavy, &larger); got != larger {
		t.Fatalf("heavy override above floor = %d, want %d", got, larger)
	}
	if got := SessionBudget(WorkloadLight, nil); got != MemoryLightBytes {
		t.Fatalf("nil light override = %d, want %d", got, MemoryLightBytes)
	}
	if got := SessionBudget(WorkloadHeavy, ptr64(0)); got != MemoryHeavyBytes {
		t.Fatalf("invalid zero override should preserve default, got %d", got)
	}
}

func TestEvaluateUsesSessionOverrideAndReservations(t *testing.T) {
	override := int64(4 * GiB)
	in := baseInput(WorkloadStandard).WithMemory(14*GiB, 32*GiB).WithMemoryFloor(2 * GiB).WithSessionMemory(&override)
	if got := Evaluate(in).MemorySlots(); got != 3 {
		t.Fatalf("override memory slots = %d, want 3", got)
	}
	in = in.WithReservedMemory(4 * GiB)
	if got := Evaluate(in).MemorySlots(); got != 2 {
		t.Fatalf("reserved override memory slots = %d, want 2", got)
	}
	heavy := baseInput(WorkloadHeavy).WithMemory(14*GiB, 32*GiB).WithMemoryFloor(2 * GiB).WithSessionMemory(&override)
	if got := Evaluate(heavy).MemorySlots(); got != 2 {
		t.Fatalf("heavy floor memory slots = %d, want 2", got)
	}
}

func TestMemoryPolicyReserveViolation(t *testing.T) {
	override := int64(4 * GiB)
	policy := NewMemoryPolicy(2*GiB, WorkloadStandard, &override, 0, 0)
	if v := policy.reserveViolation(6 * GiB); v != nil {
		t.Fatalf("exactly floor plus one session should pass: %+v", v)
	}
	v := policy.reserveViolation(6*GiB - 1)
	if v == nil || v.Key() != MemoryReserveKey {
		t.Fatalf("below one protected session = %+v, want %s", v, MemoryReserveKey)
	}
	if got := v.Args()["budget"]; got == nil {
		t.Fatalf("reserve refusal is missing budget args: %+v", v.Args())
	}
	legacy := NewMemoryPolicy(2*GiB, WorkloadStandard, nil, 100*GiB, 100)
	if v := legacy.reserveViolation(1); v != nil {
		t.Fatalf("nil override must not add the hard reserve refusal: %+v", v)
	}
	if got := ReservedMemory(8*GiB, 4, 4*GiB); got != 16*GiB {
		t.Fatalf("ReservedMemory = %d, want max of ledger and claims", got)
	}
}

func TestNoteBytesConcurrentLedger(t *testing.T) {
	var ledger Reservations
	now := time.Unix(1_800_000_000, 0)
	const notes = 32
	var wg sync.WaitGroup
	for i := 0; i < notes; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ledger.NoteBytes("a", 3*GiB, now)
		}()
	}
	wg.Wait()
	if got := ledger.Memory("a", now); got != notes*3*GiB {
		t.Fatalf("ledger bytes = %d, want %d", got, notes*3*GiB)
	}
	ledger.Reset()
}

func TestSwapPressureFactor(t *testing.T) {
	const total = 64 * GiB
	if got := SwapPressureFactor("linux", total/2, total, 0, 1, 65, 80); got != 1 {
		t.Fatalf("healthy available memory factor = %v, want 1", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 50, 80); got != 1 {
		t.Fatalf("50%% swap factor = %v, want 1", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 65, 80); math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("65%% swap factor = %v, want 0.5", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 80, 80); got != 0 {
		t.Fatalf("80%% swap factor = %v, want 0", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 95, 80); got != 0 {
		t.Fatalf("95%% swap factor = %v, want 0", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 39, 40); got != 1 {
		t.Fatalf("39%% swap under a 40%% ceiling = %v, want 1", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 40, 40); got != 0 {
		t.Fatalf("40%% swap at a 40%% ceiling = %v, want 0", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 50, 50); got != 0 {
		t.Fatalf("50%% swap at a 50%% ceiling = %v, want 0", got)
	}
	// macosName compares used swap against 40% of RAM: 8GiB of 40GiB is 50% effective.
	if got := SwapPressureFactor("darwin", 1*GiB, 40*GiB, 8*GiB, 0, 0, 80); got != 1 {
		t.Fatalf("darwin effective 50%% factor = %v, want 1", got)
	}
}

func TestSwapFactorScalesFinalSlotCount(t *testing.T) {
	in := baseInput(WorkloadStandard)
	in.available = 40 * GiB    // (40-0)/2.5 = 16 memory slots
	in.totalMemory = 256 * GiB // available is under total/4, so swap pressure applies
	in.swapUsedPercent = 65    // factor 0.5
	in.maxSwapPercent = 80
	in.cores = 100
	got := Evaluate(in)
	if got.memorySlots != 16 || got.swapFactor != 0.5 || got.total != 8 {
		t.Fatalf("scaled result = %+v, want 16*0.5=8", got)
	}
}

func TestMacosNameSoftTargetLoadAndSmoothing(t *testing.T) {
	linux := baseInput(WorkloadStandard)
	linux.cores, linux.load1 = 8, ptr64Float(1)
	darwin := linux
	darwin.osName = "darwin"
	if got := Slots(linux); got != 7 {
		t.Fatalf("linux slots = %d, want 7", got)
	}
	if got := Slots(darwin); got != 11 {
		t.Fatalf("darwin slots = %d, want 11", got)
	}
	if got := SmoothLoad([]float64{1, 2, 3}); math.Abs(got-2.25) > 1e-9 {
		t.Fatalf("SmoothLoad(1,2,3) = %v, want 2.25", got)
	}
	if got := SmoothLoad([]float64{9, 9, 9, 1, 2, 3}); math.Abs(got-2.25) > 1e-9 {
		t.Fatalf("SmoothLoad must use the last three samples, got %v", got)
	}
	if got := SmoothLoad([]float64{math.NaN(), -1, 4}); got != 4 {
		t.Fatalf("SmoothLoad ignored invalid samples = %v, want 4", got)
	}
	darwin.load1 = nil
	darwin.loadSamples = []float64{1, 2, 3} // smoothed 2.25 -> 1.5*8-2.25=9.75 -> 9
	if got := Slots(darwin); got != 9 {
		t.Fatalf("smoothed darwin slots = %d, want 9", got)
	}
}

func TestDispatchLimitBoundsAndBasis(t *testing.T) {
	cases := []struct {
		configured, free int
		want             int
		basis            string
	}{
		{3, 0, 3, BasisConfigured},
		{3, 6, 3, BasisConfigured},
		{3, 10, 5, BasisFleetHeadroom},
		{3, 100, 12, BasisFleetHeadroom},
		{5, 4, 5, BasisConfigured},
		{0, 30, 12, BasisFleetHeadroom},
		{20, 100, 20, BasisConfigured}, // an explicit higher configured floor is never lowered
	}
	for _, tc := range cases {
		got, basis := DispatchLimit(tc.configured, tc.free)
		if got != tc.want || basis != tc.basis {
			t.Errorf("DispatchLimit(%d,%d) = %d,%s want %d,%s", tc.configured, tc.free, got, basis, tc.want, tc.basis)
		}
	}
}

func TestSpillMovabilityAndPolicies(t *testing.T) {
	if Movable("fixed", false) {
		t.Fatal("explicit fixed must not move")
	}
	if !Movable("", false) || !Movable("flexible", false) {
		t.Fatal("unset/flexible policy should be movable")
	}
	if Movable("flexible", true) {
		t.Fatal("a machine-local workspace must not move")
	}
	if ShouldSpill(SpillOff, true, 0, 5, true) {
		t.Fatal("off must not spill")
	}
	if !ShouldSpill(SpillOnRefusal, true, 0, 3, true) {
		t.Fatal("on_refusal must spill after refusal")
	}
	if ShouldSpill(SpillOnRefusal, false, 3, 8, true) {
		t.Fatal("on_refusal must not spill a task the target can take")
	}
	if !ShouldSpill(SpillProactive, false, 3, 5, true) {
		t.Fatal("proactive gap of two should move")
	}
	if ShouldSpill(SpillProactive, false, 3, 4, true) {
		t.Fatal("proactive gap below two should stay")
	}
	if ShouldSpill(SpillProactive, true, 0, 5, false) {
		t.Fatal("immovable task must never spill")
	}
}

func TestRepoPathMapping(t *testing.T) {
	paths := RepoPaths{
		"https://github.com/example/app.git": {
			"gpu-box": "/srv/repos/app",
			"mac":     "/Users/me/src/app",
		},
	}
	for _, remote := range []string{
		"https://github.com/example/app.git",
		"git@" + "github.com:example/app.git",
		"github.com/example/app",
	} {
		got, ok := RepoPath(paths, remote, "gpu-box")
		if !ok || got != "/srv/repos/app" {
			t.Errorf("RepoPath(%q) = %q,%v", remote, got, ok)
		}
	}
	if _, ok := RepoPath(paths, "https://github.com/example/other.git", "gpu-box"); ok {
		t.Fatal("unmapped repository matched")
	}
	if _, ok := RepoPath(paths, "https://github.com/example/app.git", "other-box"); ok {
		t.Fatal("unmapped machine matched")
	}
	shortKey := RepoPaths{"example/app": {"gpu-box": "/srv/repos/app"}}
	if _, ok := RepoPath(shortKey, "github.com/example/app", "gpu-box"); ok {
		t.Fatal("short repository key matched a host-qualified remote")
	}
	hostKey := RepoPaths{"github.com/example/app": {"gpu-box": "/srv/repos/app"}}
	if got, ok := RepoPath(hostKey, "example/app", "gpu-box"); !ok || got != "/srv/repos/app" {
		t.Fatalf("host-qualified key with a path-only remote = %q,%v", got, ok)
	}
	if _, ok := RepoPath(hostKey, "", "gpu-box"); ok {
		t.Fatal("empty remote matched")
	}
	if got := NormalizeRemote("GitHub.COM/Example/App.GIT/"); got != "github.com/example/app" {
		t.Fatalf("NormalizeRemote upper-case .git and slash = %q", got)
	}
	shadow := RepoPaths{
		"a.example/example/app": {"gpu-box": "/srv/host-copy"},
		"example/app":           {"gpu-box": "/srv/exact-copy"},
	}
	if got, ok := RepoPath(shadow, "example/app", "gpu-box"); !ok || got != "/srv/exact-copy" {
		t.Fatalf("exact key was shadowed by suffix match: %q,%v", got, ok)
	}
}

func TestNormalizeRemotePortsAndAtInPath(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"ssh://git@" + "github.com:22/example/app.git", "github.com/example/app"},
		{"https://github.com:443/example/app.git", "github.com/example/app"},
		{"http://github.com:80/example/app.git", "github.com/example/app"},
		{"https://git.example.test:8443/example/app.git", "git.example.test:8443/example/app"},
		{"ssh://git@" + "git.example.test:2222/example/app.git", "git.example.test:2222/example/app"},
		{"ssh://git@" + "[2001:db8::1]:22/example/app.git", "[2001:db8::1]/example/app"},
		{"ssh://git@" + "[2001:db8::1]:2222/example/app.git", "[2001:db8::1]:2222/example/app"},
		{"https://github.com/org/@team/repo.git", "github.com/org/@team/repo"},
		{"https://user:p@ss@" + "github.com/org/@team/repo.git", "github.com/org/@team/repo"},
		{"github.com/org/@team/repo.git", "github.com/org/@team/repo"},
		{"git@" + "github.com:org/@team/repo.git", "github.com/org/@team/repo"},
		{"git@" + "github.com:@team/repo.git", "github.com/@team/repo"},
		{"github.com:@team/repo.git", "github.com/@team/repo"},
		{"git@" + "[2001:db8::1]:@team/repo.git", "[2001:db8::1]/@team/repo"},
		{"[2001:db8::1]:@team/repo.git", "[2001:db8::1]/@team/repo"},
		{"org/@team/repo", "org/@team/repo"},
	}
	for _, tc := range cases {
		got := NormalizeRemote(tc.raw)
		if got != tc.want {
			t.Errorf("NormalizeRemote(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if again := NormalizeRemote(got); again != got {
			t.Errorf("NormalizeRemote(%q) not idempotent: %q -> %q", tc.raw, got, again)
		}
	}
	paths := RepoPaths{
		"https://github.com/example/app.git":            {"gpu-box": "/srv/repos/app"},
		"https://git.example.test:8443/example/app.git": {"gpu-box": "/srv/repos/port-app"},
		"https://github.com/org/@team/repo.git":         {"gpu-box": "/srv/repos/at-app"},
	}
	if got, ok := RepoPath(paths, "ssh://git@"+"github.com:22/example/app.git", "gpu-box"); !ok || got != "/srv/repos/app" {
		t.Fatalf("ssh default-port remote RepoPath = %q,%v, want /srv/repos/app", got, ok)
	}
	if got, ok := RepoPath(paths, "ssh://git@"+"git.example.test:8443/example/app.git", "gpu-box"); !ok || got != "/srv/repos/port-app" {
		t.Fatalf("explicit-port remote RepoPath = %q,%v, want /srv/repos/port-app", got, ok)
	}
	if got, ok := RepoPath(paths, "org/@team/repo", "gpu-box"); !ok || got != "/srv/repos/at-app" {
		t.Fatalf("path-only @ remote RepoPath = %q,%v, want /srv/repos/at-app", got, ok)
	}
}

func TestNormalizeRemoteCanonicalAccountPortAndNumericSCPPath(t *testing.T) {
	const principal = "account-0123456789abcdef0123456789abcdef"
	cases := []struct {
		raw  string
		want string
	}{
		// CanonicalGitOrigin output for custom SSH account on a non-default port preserves the port.
		{principal + "@" + "git.example.test:2222/org/repo", "git.example.test:2222/org/repo"},
		{principal + "@" + "[2001:db8::1]:2222/org/repo", "[2001:db8::1]:2222/org/repo"},
		{principal + "@" + "git.example.test/org/repo", "git.example.test/org/repo"},
		// Ordinary SCP remotes with numeric first path segment rewrite ':' to '/'.
		{"git@" + "git.example.test:2222/org/repo.git", "git.example.test/2222/org/repo"},
		{"alice@" + "git.example.test:2222/org/repo.git", "git.example.test/2222/org/repo"},
		{"git@" + "[2001:db8::1]:2222/org/repo.git", "[2001:db8::1]/2222/org/repo"},
		// Numeric segments outside valid TCP port range (leading zero or >65535) are paths, not ports.
		{"git.example.test:0022/org/repo.git", "git.example.test/0022/org/repo"},
		{"git.example.test:99999/org/repo.git", "git.example.test/99999/org/repo"},
		{"[2001:db8::1]:99999/org/repo.git", "[2001:db8::1]/99999/org/repo"},
	}
	for _, tc := range cases {
		got := NormalizeRemote(tc.raw)
		if got != tc.want {
			t.Errorf("NormalizeRemote(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if again := NormalizeRemote(got); again != got {
			t.Errorf("NormalizeRemote(%q) not idempotent: %q -> %q", tc.raw, got, again)
		}
	}

	paths := RepoPaths{
		"https://git.example.test:2222/org/repo.git": {"gpu-box": "/srv/repos/custom-port"},
		"https://[2001:db8::1]:2222/org/repo.git":    {"gpu-box": "/srv/repos/ipv6-port"},
	}
	if got, ok := RepoPath(paths, principal+"@"+"git.example.test:2222/org/repo", "gpu-box"); !ok || got != "/srv/repos/custom-port" {
		t.Fatalf("RepoPath canonical account host:port = %q,%v, want /srv/repos/custom-port", got, ok)
	}
	if got, ok := RepoPath(paths, principal+"@"+"[2001:db8::1]:2222/org/repo", "gpu-box"); !ok || got != "/srv/repos/ipv6-port" {
		t.Fatalf("RepoPath canonical account ipv6:port = %q,%v, want /srv/repos/ipv6-port", got, ok)
	}
}

func TestLoadHistoryRejectsOutOfOrderSamples(t *testing.T) {
	var history LoadHistory
	history.Observe("box", 100, 1)
	history.Observe("box", 102, 3)
	got := history.Observe("box", 101, 2)
	if len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("samples after an older timestamp = %v, want [1 3]", got)
	}
	got = history.Observe("box", 102, 9)
	if len(got) != 2 || got[1] != 3 {
		t.Fatalf("samples after a duplicate timestamp = %v, want [1 3]", got)
	}
}

func TestSmoothedLoadFallsBackWhenSamplesAreInvalid(t *testing.T) {
	highLoad := 7.5
	in := baseInput(WorkloadStandard).
		WithCores(8).
		WithLoad1(&highLoad).
		WithLoadSamples([]float64{math.NaN(), math.Inf(1), math.Inf(-1), -2.0})
	res := Evaluate(in)
	if res.Load1() != highLoad || res.CPUSlots() != 0 {
		t.Fatalf("invalid loadSamples with valid load1: got load1=%v cpuSlots=%d, want load1=%v cpuSlots=0",
			res.Load1(), res.CPUSlots(), highLoad)
	}

	// Without a fallback load1, invalid-only samples behave as unreported load (unlimited CPU slots).
	inNoFallback := baseInput(WorkloadStandard).
		WithCores(8).
		WithLoadSamples([]float64{math.NaN(), -1.0})
	resNoFallback := Evaluate(inNoFallback)
	if resNoFallback.CPUSlots() != UnlimitedSlots {
		t.Fatalf("invalid loadSamples without load1: got cpuSlots=%d, want UnlimitedSlots (%d)",
			resNoFallback.CPUSlots(), UnlimitedSlots)
	}
}

func TestCPUSlotsAndSwapPressureFactorGuardNonFiniteFloats(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		target, load, perSlot float64
	}{
		{"nan load", 1.0, math.NaN(), 1.0},
		{"nan target", math.NaN(), 0.5, 1.0},
		{"nan perSlot", 1.0, 0.5, math.NaN()},
		{"inf target", math.Inf(1), 0.5, 1.0},
		{"neg inf load", 1.0, math.Inf(-1), 1.0},
		{"inf perSlot", 1.0, 0.5, math.Inf(1)},
	} {
		if got := CPUSlots(8, tc.target, tc.load, tc.perSlot); got != 0 {
			t.Errorf("CPUSlots(%s) = %d, want 0", tc.name, got)
		}
	}

	if f := SwapPressureFactor("linux", 1*GiB, 16*GiB, 0, 0, 65, math.NaN()); math.IsNaN(f) || f < 0 || f > 1 {
		t.Fatalf("SwapPressureFactor with NaN maxSwap = %v, want finite in [0, 1]", f)
	}
	if f := SwapPressureFactor("linux", 1*GiB, 16*GiB, 0, 0, math.NaN(), 80); math.IsNaN(f) || f < 0 || f > 1 {
		t.Fatalf("SwapPressureFactor with NaN swapUsedPercent = %v, want finite in [0, 1]", f)
	}

	in := baseInput(WorkloadStandard).
		WithMemory(2*GiB+MemoryStandardBytes, 32*GiB).
		WithMemoryFloor(2 * GiB).
		WithSwapUsedPercent(math.NaN()).
		WithMaxSwapPercent(math.NaN())
	res := Evaluate(in)
	if math.IsNaN(res.SwapFactor()) || res.SwapFactor() < 0 || res.SwapFactor() > 1 || res.Total() < 0 {
		t.Fatalf("Evaluate with NaN swap params = %+v, want finite swapFactor in [0,1] and non-negative total", res)
	}
}

func TestRapidLoadAdmitFiniteInvariants(t *testing.T) {
	drawFloat := func(rt *rapid.T, label string) float64 {
		switch rapid.IntRange(0, 6).Draw(rt, label+"_kind") {
		case 0:
			return math.NaN()
		case 1:
			return math.Inf(1)
		case 2:
			return math.Inf(-1)
		case 3:
			return -rapid.Float64Range(0.1, 100).Draw(rt, label+"_neg")
		default:
			return rapid.Float64Range(0, 200).Draw(rt, label+"_val")
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		cores := rapid.IntRange(-2, 64).Draw(rt, "cores")
		load1 := drawFloat(rt, "load1")
		nSamples := rapid.IntRange(0, 5).Draw(rt, "nsamples")
		samples := make([]float64, nSamples)
		for i := range samples {
			samples[i] = drawFloat(rt, "sample")
		}
		swapPct := drawFloat(rt, "swap_pct")
		maxSwap := drawFloat(rt, "max_swap")

		in := baseInput(WorkloadStandard).
			WithCores(cores).
			WithMemory(16*GiB, 128*GiB).
			WithLoad1(&load1).
			WithLoadSamples(samples).
			WithSwapUsedPercent(swapPct).
			WithMaxSwapPercent(maxSwap)
		res := Evaluate(in)
		if math.IsNaN(res.SwapFactor()) || math.IsInf(res.SwapFactor(), 0) || res.SwapFactor() < 0 || res.SwapFactor() > 1 {
			rt.Fatalf("non-finite or out-of-range SwapFactor: %v", res.SwapFactor())
		}
		if math.IsNaN(res.Load1()) || math.IsInf(res.Load1(), 0) || res.Load1() < 0 {
			rt.Fatalf("invalid Load1: %v", res.Load1())
		}
		if res.Total() < 0 || res.CPUSlots() < 0 || res.MemorySlots() < 0 || res.DiskSlots() < 0 {
			rt.Fatalf("negative slot count in %+v", res)
		}
	})
}

func testFacts(t *testing.T, osName string, cores int, memTotal, available int64) ResourceFacts {
	t.Helper()
	f, reason := AssembleResourceFacts(osName, cores, &proto.MetricSample{
		MemTotal: memTotal,
		MemUsed:  memTotal - available,
	}, nil, nil, "")
	if reason != "" {
		t.Fatalf("AssembleResourceFacts(%d, %d) failed: %s", memTotal, available, reason)
	}
	return f
}

func hasViolationKey(vs []Violation, key string) bool {
	for _, v := range vs {
		if v.Key() == key {
			return true
		}
	}
	return false
}

func TestAdaptiveHeavyProportionalBudgetAndZeroConfigClusters(t *testing.T) {
	zeroCfg := assistantwire.AdaptivePlacementConfig{Enabled: true}

	// Zero-config proportional heavy budget scales across arbitrary host sizes without hardcoding 6 GiB
	// or dropping below MemoryStandardBytes.
	for _, tc := range []struct {
		name     string
		memTotal int64
		override *int64
		want     int64
	}{
		{"unknown total stays above standard", 0, nil, 2 * MemoryStandardBytes},
		{"8 GiB host never below standard and never 6 GiB deadlock", 8 * GiB, nil, MemoryStandardBytes},
		{"16 GiB host 25 percent", 16 * GiB, nil, 4 * GiB},
		{"24 GiB host 25 percent", 24 * GiB, nil, 6 * GiB},
		{"32 GiB host reaches cap", 32 * GiB, nil, 8 * GiB},
		{"48 GiB Mac capped cleanly", 48 * GiB, nil, 8 * GiB},
		{"64 GiB host capped cleanly", 64 * GiB, nil, 8 * GiB},
		{"512 GiB host never over-reserves", 512 * GiB, nil, 8 * GiB},
		{"8 GiB with 3 GiB session override honors override without 6 GiB deadlock", 8 * GiB, ptr64(3 * GiB), 3 * GiB},
		{"16 GiB with 3 GiB session override keeps 4 GiB proportional floor", 16 * GiB, ptr64(3 * GiB), 4 * GiB},
		{"16 GiB with 9 GiB session override honors larger override", 16 * GiB, ptr64(9 * GiB), 9 * GiB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AdaptiveHeavyBudget(tc.memTotal, tc.override, zeroCfg); got != tc.want {
				t.Fatalf("AdaptiveHeavyBudget(%d) = %d, want %d", tc.memTotal, got, tc.want)
			}
			if got := EffectiveSessionBudget(WorkloadHeavy, tc.override, zeroCfg, tc.memTotal); got != tc.want {
				t.Fatalf("EffectiveSessionBudget(heavy, %d) = %d, want %d", tc.memTotal, got, tc.want)
			}
			if got := EffectiveSessionBudget(WorkloadHeavy, tc.override, zeroCfg, tc.memTotal); got < MemoryStandardBytes {
				t.Fatalf("adaptive heavy budget %d fell below standard %d", got, MemoryStandardBytes)
			}
		})
	}

	// Single-host and heterogeneous clusters stay runnable for heavy under zero-config adaptive placement
	// while enforcing the exact 1-byte safety headroom boundary.
	for _, tc := range []struct {
		name      string
		osName    string
		memTotal  int64
		floor     int64
		wantSlots int
	}{
		{"single 8 GiB linux", "linux", 8 * GiB, 2 * GiB, 1},
		{"16 GiB linux", "linux", 16 * GiB, 2 * GiB, 1},
		{"32 GiB linux", "linux", 32 * GiB, 2 * GiB, 1},
		{"48 GiB macOS", "darwin", 48 * GiB, 4 * GiB, 1},
		{"64 GiB linux", "linux", 64 * GiB, 2 * GiB, 1},
	} {
		t.Run("cluster/"+tc.name, func(t *testing.T) {
			budget := AdaptiveHeavyBudget(tc.memTotal, nil, zeroCfg)
			exactAvail := tc.floor + budget
			pol := NewMemoryPolicy(tc.floor, WorkloadHeavy, nil, 0, 0).WithAdaptivePlacement(zeroCfg)

			// 1 byte below proportional safety headroom -> refused with MemoryReserveKey.
			fShort := testFacts(t, tc.osName, 8, tc.memTotal, exactAvail-1)
			vsShort := CoreViolations(fShort, tc.floor, 20, 4.0, 80.0, 0, 0, true, pol)
			if !hasViolationKey(vsShort, MemoryReserveKey) || hasViolationKey(vsShort, MemoryTotalKey) {
				t.Fatalf("1 byte short on %s violations = %+v, want only %s", tc.name, vsShort, MemoryReserveKey)
			}
			// Exact proportional safety headroom -> runnable.
			fExact := testFacts(t, tc.osName, 8, tc.memTotal, exactAvail)
			if vsExact := CoreViolations(fExact, tc.floor, 20, 4.0, 80.0, 0, 0, true, pol); len(vsExact) != 0 {
				t.Fatalf("exact headroom on %s violations = %+v, want none", tc.name, vsExact)
			}
			inExact := baseInput(WorkloadHeavy).WithOS(tc.osName).WithMemory(exactAvail, tc.memTotal).
				WithMemoryFloor(tc.floor).WithAdaptivePlacement(zeroCfg)
			if got := Evaluate(inExact).MemorySlots(); got != tc.wantSlots {
				t.Fatalf("Evaluate exact headroom on %s memory slots = %d, want %d", tc.name, got, tc.wantSlots)
			}
		})
	}

	// Disabled switch preserves legacy SessionBudget identically.
	disabled := assistantwire.AdaptivePlacementConfig{Enabled: false}
	if got := EffectiveSessionBudget(WorkloadHeavy, nil, disabled, 8*GiB); got != MemoryHeavyBytes {
		t.Fatalf("disabled heavy budget = %d, want legacy %d", got, MemoryHeavyBytes)
	}
	if got := EffectiveSessionBudget(WorkloadStandard, nil, zeroCfg, 64*GiB); got != MemoryStandardBytes {
		t.Fatalf("standard budget = %d, want %d", got, MemoryStandardBytes)
	}
	if got := EffectiveSessionBudget(WorkloadLight, nil, zeroCfg, 64*GiB); got != MemoryLightBytes {
		t.Fatalf("light budget = %d, want %d", got, MemoryLightBytes)
	}
}

func TestAdaptivePlacementOneByteBoundaries(t *testing.T) {
	const (
		minTotal  = 24 * GiB
		prefTotal = 48 * GiB
		floor     = 2 * GiB
		reserved  = 1 * GiB
	)
	cfg := assistantwire.AdaptivePlacementConfig{
		Enabled:                  true,
		HeavyMinTotalBytes:       minTotal,
		HeavyPreferredTotalBytes: prefTotal,
	}

	// 1. Optional hard heavy_min_total_bytes: min_total - 1 fails with MemoryTotalKey; exact min_total passes.
	for _, tc := range []struct {
		name     string
		memTotal int64
		wantFail bool
	}{
		{"one byte below min_total", minTotal - 1, true},
		{"exact min_total", minTotal, false},
		{"above min_total", minTotal + 1, false},
	} {
		t.Run("total/"+tc.name, func(t *testing.T) {
			f := testFacts(t, "linux", 8, tc.memTotal, 12*GiB)
			pol := NewMemoryPolicy(floor, WorkloadHeavy, nil, reserved, 0).WithAdaptivePlacement(cfg)
			vs := CoreViolations(f, floor, 20, 4.0, 80.0, 0, 0, true, pol)
			gotFail := hasViolationKey(vs, MemoryTotalKey)
			if gotFail != tc.wantFail {
				t.Fatalf("CoreViolations(memTotal=%d) = %+v, want MemoryTotalKey=%v", tc.memTotal, vs, tc.wantFail)
			}
			in := baseInput(WorkloadHeavy).WithMemory(12*GiB, tc.memTotal).WithMemoryFloor(floor).WithReservedMemory(reserved).WithAdaptivePlacement(cfg)
			res := Evaluate(in)
			if tc.wantFail && (res.Total() != 0 || res.LimitedBy() != "memory_total") {
				t.Fatalf("Evaluate below min_total = %+v, want total=0 limitedBy=memory_total", res)
			}
			if !tc.wantFail && res.Total() < 1 {
				t.Fatalf("Evaluate at/above min_total = %+v, want total>=1", res)
			}
		})
	}

	// 2. Hard headroom formula: available - floor - reserved >= effective heavy budget (proportional or override).
	for _, tc := range []struct {
		name           string
		memTotal       int64
		sessionBudget  *int64
		headroomBudget int64
		wantEffective  int64
	}{
		{"proportional 64 GiB default 8 GiB", 64 * GiB, nil, 0, 8 * GiB},
		{"proportional 32 GiB with smaller session override keeps 8 GiB", 32 * GiB, ptr64(3 * GiB), 0, 8 * GiB},
		{"proportional 64 GiB with larger session override 10 GiB", 64 * GiB, ptr64(10 * GiB), 0, 10 * GiB},
		{"explicit headroom override 5 GiB", 64 * GiB, nil, 5 * GiB, 5 * GiB},
		{"explicit headroom override 10 GiB", 64 * GiB, nil, 10 * GiB, 10 * GiB},
		{"max of explicit headroom and session override", 64 * GiB, ptr64(12 * GiB), 10 * GiB, 12 * GiB},
	} {
		t.Run("headroom/"+tc.name, func(t *testing.T) {
			runCfg := cfg
			runCfg.HeavyMinHeadroomBytes = tc.headroomBudget
			if got := EffectiveSessionBudget(WorkloadHeavy, tc.sessionBudget, runCfg, tc.memTotal); got != tc.wantEffective {
				t.Fatalf("EffectiveSessionBudget = %d, want %d", got, tc.wantEffective)
			}
			exactAvail := floor + reserved + tc.wantEffective
			// One byte short -> refused with MemoryReserveKey (never MemoryTotalKey).
			fShort := testFacts(t, "linux", 8, tc.memTotal, exactAvail-1)
			pol := NewMemoryPolicy(floor, WorkloadHeavy, tc.sessionBudget, reserved, 0).WithAdaptivePlacement(runCfg)
			vsShort := CoreViolations(fShort, floor, 20, 4.0, 80.0, 0, 0, true, pol)
			if !hasViolationKey(vsShort, MemoryReserveKey) || hasViolationKey(vsShort, MemoryTotalKey) {
				t.Fatalf("one byte short violations = %+v, want only %s", vsShort, MemoryReserveKey)
			}
			inShort := baseInput(WorkloadHeavy).WithMemory(exactAvail-1, tc.memTotal).WithMemoryFloor(floor).
				WithSessionMemory(tc.sessionBudget).WithReservedMemory(reserved).WithAdaptivePlacement(runCfg)
			if got := Evaluate(inShort).Total(); got != 0 {
				t.Fatalf("Evaluate one byte short = %d, want 0", got)
			}

			// Exact threshold -> passes with zero violations and 1 memory slot.
			fExact := testFacts(t, "linux", 8, tc.memTotal, exactAvail)
			vsExact := CoreViolations(fExact, floor, 20, 4.0, 80.0, 0, 0, true, pol)
			if len(vsExact) != 0 {
				t.Fatalf("exact threshold violations = %+v, want none", vsExact)
			}
			inExact := baseInput(WorkloadHeavy).WithMemory(exactAvail, tc.memTotal).WithMemoryFloor(floor).
				WithSessionMemory(tc.sessionBudget).WithReservedMemory(reserved).WithAdaptivePlacement(runCfg)
			if got := Evaluate(inExact).MemorySlots(); got != 1 {
				t.Fatalf("Evaluate exact threshold memory slots = %d, want 1", got)
			}
		})
	}

	// 3. Optional soft heavy_preferred_total_bytes 1-byte boundary.
	if HeavyPreferredMatch(prefTotal-1, WorkloadHeavy, cfg) {
		t.Fatal("heavy_preferred_total - 1 must not match preferred tier")
	}
	if !HeavyPreferredMatch(prefTotal, WorkloadHeavy, cfg) {
		t.Fatal("exact heavy_preferred_total must match preferred tier")
	}
	if HeavyPreferredMatch(prefTotal, WorkloadStandard, cfg) {
		t.Fatal("standard workload must not match heavy preferred tier")
	}
	disabled := cfg
	disabled.Enabled = false
	if HeavyPreferredMatch(prefTotal, WorkloadHeavy, disabled) {
		t.Fatal("disabled adaptive placement must not match preferred tier")
	}
}

func TestAdaptivePlacementDistinctReasonsNonDowngradeAndGuards(t *testing.T) {
	const floor = 2 * GiB
	cfg := assistantwire.AdaptivePlacementConfig{
		Enabled:                  true,
		HeavyMinTotalBytes:       24 * GiB,
		HeavyPreferredTotalBytes: 48 * GiB,
	}

	// Case 1: Total capacity too low, headroom ample -> only MemoryTotalKey (not MemoryReserveKey).
	fSmall := testFacts(t, "linux", 8, 16*GiB, 12*GiB)
	polHeavy := NewMemoryPolicy(floor, " HEAVY ", nil, 0, 0).WithAdaptivePlacement(cfg)
	vsSmall := CoreViolations(fSmall, floor, 20, 4.0, 80.0, 0, 0, true, polHeavy)
	if len(vsSmall) != 1 || vsSmall[0].Key() != MemoryTotalKey {
		t.Fatalf("small-total violations = %+v, want only %s", vsSmall, MemoryTotalKey)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		msg := i18n.T(lang, vsSmall[0].Key(), vsSmall[0].Args())
		if msg == "" || strings.ContainsAny(msg, "{}") || !strings.Contains(msg, "16.0 GiB") || !strings.Contains(msg, "24.0 GiB") {
			t.Fatalf("locale %s rendered invalid total-memory refusal: %q", lang, msg)
		}
	}

	// Case 2: Total capacity OK (32 GiB >= 24 GiB), headroom 7 GiB (>= standard 2.5 GiB, < 32 GiB proportional heavy 8 GiB)
	// -> refused with MemoryReserveKey; heavy is NEVER downgraded to standard.
	fTight := testFacts(t, "linux", 8, 32*GiB, 9*GiB)
	vsTight := CoreViolations(fTight, floor, 20, 4.0, 80.0, 0, 0, true, polHeavy)
	if len(vsTight) != 1 || vsTight[0].Key() != MemoryReserveKey {
		t.Fatalf("tight-headroom violations = %+v, want only %s", vsTight, MemoryReserveKey)
	}
	if admissionline.IsMemoryPressureRefusal(MemoryTotalKey) {
		t.Fatal("MemoryTotalKey must not trigger idle-agent memory reclamation")
	}
	if !admissionline.ResourceRefusal(MemoryTotalKey) {
		t.Fatal("MemoryTotalKey should remain a resource refusal for supervision notice")
	}

	// Case 3: Both total capacity and headroom insufficient -> MemoryTotalKey is reported first.
	fBoth := testFacts(t, "linux", 8, 16*GiB, 5*GiB)
	vsBoth := CoreViolations(fBoth, floor, 20, 4.0, 80.0, 0, 0, true, polHeavy)
	if len(vsBoth) < 2 || vsBoth[0].Key() != MemoryTotalKey || !hasViolationKey(vsBoth, MemoryReserveKey) {
		t.Fatalf("both-insufficient violations = %+v, want %s first and %s present", vsBoth, MemoryTotalKey, MemoryReserveKey)
	}

	// Case 4: Standard, light, and disabled policy stay unaffected on the hard gate.
	for _, wl := range []string{WorkloadStandard, WorkloadLight} {
		polOther := NewMemoryPolicy(floor, wl, nil, 0, 0).WithAdaptivePlacement(cfg)
		if vs := CoreViolations(fBoth, floor, 20, 4.0, 80.0, 0, 0, true, polOther); len(vs) != 0 {
			t.Fatalf("workload %s should ignore heavy memory gate: %+v", wl, vs)
		}
	}
	disabled := cfg
	disabled.Enabled = false
	polOff := NewMemoryPolicy(floor, WorkloadHeavy, nil, 0, 0).WithAdaptivePlacement(disabled)
	if vs := CoreViolations(fBoth, floor, 20, 4.0, 80.0, 0, 0, true, polOff); len(vs) != 0 {
		t.Fatalf("disabled adaptive placement must preserve legacy hard line: %+v", vs)
	}

	// Case 5: Swap, process limit, load, and disk checks still apply on a big preferred host.
	procs := 20
	load1 := 40.0
	fBusy, reason := AssembleResourceFacts("linux", 8, &proto.MetricSample{
		MemTotal:    64 * GiB,
		MemUsed:     50 * GiB, // 14 GiB available (< 64/4 = 16 GiB, so swap line applies)
		SwapTotal:   10 * GiB,
		SwapUsed:    9 * GiB, // 90% >= 80%
		ClaudeProcs: &procs,
		Load:        &load1,
		Disks:       []proto.DiskSpace{{Mount: "/", Total: 100 * GiB, Free: 2 * GiB}},
	}, ptr64(2*GiB), ptr64(100*GiB), "/")
	if reason != "" {
		t.Fatalf("AssembleResourceFacts failed: %s", reason)
	}
	vsBusy := CoreViolations(fBusy, floor, 20, 4.0, 80.0, 0, 20, true, polHeavy)
	for _, wantKey := range []string{"assistant-tasks.admission_swap", "assistant-tasks.admission_procs", "assistant-tasks.admission_load"} {
		if !hasViolationKey(vsBusy, wantKey) {
			t.Fatalf("preferred host missing preserved refusal %s in %+v", wantKey, vsBusy)
		}
	}
	if vsDisk := DiskViolations(fBusy, 10*GiB); !hasViolationKey(vsDisk, admissionline.FreeDiskKey) {
		t.Fatalf("preferred host missing preserved disk refusal: %+v", vsDisk)
	}

	// Case 6: Stale external signal reading fails open without weakening local adaptive heavy enforcement.
	now := time.Unix(1_800_000_000, 0)
	staleExt := ExternalFromSample(&proto.ExternalSignalSample{
		HeavyPresent:       true,
		HeavyReservedBytes: 32 * GiB,
		HeavySampleUnix:    now.Add(-DefaultHeavyJobsMaxAge - time.Second).Unix(),
		HostPresent:        true,
		HostAvailableBytes: 1 * GiB,
		HostSampleUnix:     now.Add(-DefaultHostMemoryMaxAge - time.Second).Unix(),
	}, assistantwire.ExternalSignalConfig{Enabled: true, HostMemoryMinAvailableBytes: 4 * GiB}, now)
	polStaleExt := NewMemoryPolicy(floor, WorkloadHeavy, nil, 0, 0, staleExt).WithAdaptivePlacement(cfg)
	if vs := CoreViolations(fTight, floor, 20, 4.0, 80.0, 0, 0, true, polStaleExt); len(vs) != 1 || vs[0].Key() != MemoryReserveKey {
		t.Fatalf("stale external reading should keep local heavy headroom refusal: %+v", vs)
	}
	fRoomy := testFacts(t, "linux", 8, 32*GiB, 12*GiB)
	if vs := CoreViolations(fRoomy, floor, 20, 4.0, 80.0, 0, 0, true, polStaleExt); len(vs) != 0 {
		t.Fatalf("stale external reading should not falsely block roomy host: %+v", vs)
	}
}

func TestRapidAdaptiveHeavyAvailableMonotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		memTotal := rapid.Int64Range(1*GiB, 256*GiB).Draw(rt, "mem_total")
		avail1 := rapid.Int64Range(0, memTotal).Draw(rt, "avail1")
		avail2 := rapid.Int64Range(avail1, memTotal).Draw(rt, "avail2")
		floor := rapid.Int64Range(0, 16*GiB).Draw(rt, "floor")
		reserved := rapid.Int64Range(0, 64*GiB).Draw(rt, "reserved")
		claims := rapid.IntRange(0, 4).Draw(rt, "claims")

		var override *int64
		if rapid.Bool().Draw(rt, "has_override") {
			v := rapid.Int64Range(1*GiB, 16*GiB).Draw(rt, "override")
			override = &v
		}
		var minTotal, prefTotal, minHeadroom int64
		if rapid.Bool().Draw(rt, "has_min_total") {
			minTotal = rapid.Int64Range(1*GiB, 128*GiB).Draw(rt, "min_total")
		}
		if rapid.Bool().Draw(rt, "has_pref") {
			prefTotal = rapid.Int64Range(minTotal, max(minTotal, 192*GiB)).Draw(rt, "pref_total")
		}
		if rapid.Bool().Draw(rt, "has_headroom") {
			minHeadroom = rapid.Int64Range(1*GiB, 24*GiB).Draw(rt, "min_headroom")
		}
		cfg := assistantwire.AdaptivePlacementConfig{
			Enabled:                  rapid.Bool().Draw(rt, "enabled"),
			HeavyMinTotalBytes:       minTotal,
			HeavyPreferredTotalBytes: prefTotal,
			HeavyMinHeadroomBytes:    minHeadroom,
		}
		swapTotal := rapid.Int64Range(0, 32*GiB).Draw(rt, "swap_total")
		swapUsed := int64(0)
		if swapTotal > 0 {
			swapUsed = rapid.Int64Range(0, swapTotal).Draw(rt, "swap_used")
		}
		cores := rapid.IntRange(1, 64).Draw(rt, "cores")
		load1 := rapid.Float64Range(0, float64(cores)*2).Draw(rt, "load1")

		f1, r1 := AssembleResourceFacts("linux", cores, &proto.MetricSample{
			MemTotal: memTotal, MemUsed: memTotal - avail1, SwapUsed: swapUsed, SwapTotal: swapTotal, Load: &load1,
		}, nil, nil, "")
		f2, r2 := AssembleResourceFacts("linux", cores, &proto.MetricSample{
			MemTotal: memTotal, MemUsed: memTotal - avail2, SwapUsed: swapUsed, SwapTotal: swapTotal, Load: &load1,
		}, nil, nil, "")
		if r1 != "" || r2 != "" {
			rt.Fatalf("unexpected assemble failure: %q / %q", r1, r2)
		}

		pol := NewMemoryPolicy(floor, WorkloadHeavy, override, reserved, claims).WithAdaptivePlacement(cfg)
		v1 := CoreViolations(f1, floor, 20, 4.0, 80.0, claims, 0, true, pol)
		v2 := CoreViolations(f2, floor, 20, 4.0, 80.0, claims, 0, true, pol)
		if len(v1) == 0 && len(v2) > 0 {
			rt.Fatalf("increasing available memory from %d to %d caused eligible host to drop out: %+v", avail1, avail2, v2)
		}

		in1 := baseInput(WorkloadHeavy).WithCores(cores).WithLoad1(&load1).WithMemory(avail1, memTotal).
			WithMemoryFloor(floor).WithSessionMemory(override).WithReservedMemory(reserved).
			WithSwap(swapUsed, swapTotal).WithAdaptivePlacement(cfg)
		in2 := in1.WithMemory(avail2, memTotal)
		res1, res2 := Evaluate(in1), Evaluate(in2)
		if res2.MemorySlots() < res1.MemorySlots() || res2.Total() < res1.Total() {
			rt.Fatalf("increasing available memory reduced slots: %+v -> %+v", res1, res2)
		}
		if HeadroomBytes(avail2, floor, reserved) < HeadroomBytes(avail1, floor, reserved) {
			rt.Fatalf("HeadroomBytes decreased as available increased: %d -> %d", avail1, avail2)
		}
	})
}

func TestRapidAdaptiveHeavyReservedAntitonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		memTotal := rapid.Int64Range(1*GiB, 256*GiB).Draw(rt, "mem_total")
		available := rapid.Int64Range(0, memTotal).Draw(rt, "available")
		floor := rapid.Int64Range(0, 16*GiB).Draw(rt, "floor")
		reserved1 := rapid.Int64Range(0, 64*GiB).Draw(rt, "reserved1")
		reserved2 := rapid.Int64Range(reserved1, 128*GiB).Draw(rt, "reserved2")
		claims1 := rapid.IntRange(0, 4).Draw(rt, "claims1")
		claims2 := rapid.IntRange(claims1, 8).Draw(rt, "claims2")

		var override *int64
		if rapid.Bool().Draw(rt, "has_override") {
			v := rapid.Int64Range(1*GiB, 16*GiB).Draw(rt, "override")
			override = &v
		}
		var minTotal, minHeadroom int64
		if rapid.Bool().Draw(rt, "has_min_total") {
			minTotal = rapid.Int64Range(1*GiB, 128*GiB).Draw(rt, "min_total")
		}
		if rapid.Bool().Draw(rt, "has_headroom") {
			minHeadroom = rapid.Int64Range(1*GiB, 24*GiB).Draw(rt, "min_headroom")
		}
		cfg := assistantwire.AdaptivePlacementConfig{
			Enabled:               rapid.Bool().Draw(rt, "enabled"),
			HeavyMinTotalBytes:    minTotal,
			HeavyMinHeadroomBytes: minHeadroom,
		}
		f, reason := AssembleResourceFacts("linux", 16, &proto.MetricSample{
			MemTotal: memTotal, MemUsed: memTotal - available,
		}, nil, nil, "")
		if reason != "" {
			rt.Fatalf("unexpected assemble failure: %q", reason)
		}

		pol1 := NewMemoryPolicy(floor, WorkloadHeavy, override, reserved1, claims1).WithAdaptivePlacement(cfg)
		pol2 := NewMemoryPolicy(floor, WorkloadHeavy, override, reserved2, claims2).WithAdaptivePlacement(cfg)
		v1 := CoreViolations(f, floor, 20, 4.0, 80.0, claims1, 0, true, pol1)
		v2 := CoreViolations(f, floor, 20, 4.0, 80.0, claims2, 0, true, pol2)
		if len(v1) > 0 && len(v2) == 0 {
			rt.Fatalf("increasing reservations (%d/%d -> %d/%d) admitted a previously refused host (v1=%+v)",
				reserved1, claims1, reserved2, claims2, v1)
		}

		in1 := baseInput(WorkloadHeavy).WithMemory(available, memTotal).WithMemoryFloor(floor).
			WithSessionMemory(override).WithReservedMemory(reserved1).WithAdaptivePlacement(cfg)
		in2 := in1.WithReservedMemory(reserved2)
		res1, res2 := Evaluate(in1), Evaluate(in2)
		if res2.MemorySlots() > res1.MemorySlots() || res2.Total() > res1.Total() {
			rt.Fatalf("increasing reservations increased slots: %+v -> %+v", res1, res2)
		}
		if HeadroomBytes(available, floor, reserved2) > HeadroomBytes(available, floor, reserved1) {
			rt.Fatalf("HeadroomBytes increased as reserved increased: %d -> %d", reserved1, reserved2)
		}
	})
}
