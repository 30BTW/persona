package placement

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }
func intPtr(v int) *int      { return &v }

func TestEffectiveDiskFree(t *testing.T) {
	free, total, mount := EffectiveDiskFree([]proto.DiskSpace{
		{Mount: "/", Free: 200 * giB, Total: 500 * giB},
		{Mount: "/workspace", Free: 12 * giB, Total: 250 * giB},
		{Mount: "/zero", Free: 0, Total: 0},
	}, 100*giB, 500*giB)
	if free == nil || total == nil || *free != 12*giB || *total != 250*giB || mount != "/workspace" {
		t.Fatalf("got (%v, %v, %q), want (12GiB, 250GiB, /workspace)", free, total, mount)
	}

	free, total, mount = EffectiveDiskFree(nil, 350*giB, 500*giB)
	if free == nil || total == nil || *free != 150*giB || *total != 500*giB || mount != "" {
		t.Fatalf("system fallback got (%v, %v, %q), want (150GiB, 500GiB, \"\")", free, total, mount)
	}

	for name, tc := range map[string]struct {
		used, total int64
	}{
		"unreported": {0, 0},
		"zero-used":  {0, 500 * giB},
		"over-total": {600 * giB, 500 * giB},
	} {
		free, total, mount = EffectiveDiskFree(nil, tc.used, tc.total)
		if free != nil || total != nil || mount != "" {
			t.Fatalf("%s: got (%v, %v, %q), want nil", name, free, total, mount)
		}
	}
}

func TestScoreCandidateAndCompareDiskAware(t *testing.T) {
	t.Run("healthy-disk-beats-ample-ram-low-disk", func(t *testing.T) {
		lowDisk, ok := ScoreCandidate("ram-rich-low-disk", 64*giB, i64(6*giB), 0, f64(0.1), 16)
		if !ok {
			t.Fatal("expected score for ram-rich-low-disk")
		}
		healthy, ok := ScoreCandidate("balanced-healthy", 16*giB, i64(200*giB), 1, f64(2.0), 8)
		if !ok {
			t.Fatal("expected score for balanced-healthy")
		}
		if CompareScores(healthy, lowDisk) >= 0 {
			t.Fatalf("healthy disk %+v should rank ahead of low disk %+v", healthy, lowDisk)
		}
	})

	t.Run("disk-constrained-effective-slots-raise-ratio", func(t *testing.T) {
		tight, _ := ScoreCandidate("tight-disk", 32*giB, i64(25*giB), 2, f64(0.5), 8)
		open, _ := ScoreCandidate("open-disk", 32*giB, i64(200*giB), 2, f64(2.0), 8)
		if CompareScores(open, tight) >= 0 {
			t.Fatalf("open-disk %+v should beat disk-constrained %+v", open, tight)
		}
	})

	t.Run("equal-memory-and-healthy-disk-prefers-more-disk", func(t *testing.T) {
		small, _ := ScoreCandidate("disk-50g", 16*giB, i64(50*giB), 0, f64(0.1), 8)
		large, _ := ScoreCandidate("disk-400g", 16*giB, i64(400*giB), 0, f64(2.0), 8)
		if CompareScores(large, small) >= 0 {
			t.Fatalf("400GiB disk %+v should beat 50GiB disk %+v on equal RAM/ratio", large, small)
		}
	})

	t.Run("unreported-disk-degrades-safely-and-preserves-transitivity", func(t *testing.T) {
		unreported, _ := ScoreCandidate("legacy-node", 16*giB, nil, 0, f64(0.2), 8)
		healthy, _ := ScoreCandidate("reported-healthy", 16*giB, i64(100*giB), 0, f64(0.5), 8)
		lowDisk, _ := ScoreCandidate("reported-low", 32*giB, i64(5*giB), 0, f64(0.1), 8)
		scores := []CandidateScore{lowDisk, unreported, healthy}
		slices.SortFunc(scores, CompareScores)
		got := []string{scores[0].MachineID(), scores[1].MachineID(), scores[2].MachineID()}
		want := []string{"reported-healthy", "legacy-node", "reported-low"}
		if !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
		if !(CompareScores(scores[0], scores[1]) < 0 && CompareScores(scores[1], scores[2]) < 0 && CompareScores(scores[0], scores[2]) < 0) {
			t.Fatalf("strict weak ordering violated: %+v", scores)
		}
	})
}

func TestFreeSlotsOnlyComeFromDynamicResolution(t *testing.T) {
	h, score := BuildHeadroomAndScore("box", 16*giB, 32*giB, nil, nil, "/", intPtr(0), 0, 8, f64(0.5))
	if h.FreeSlots != nil {
		t.Fatalf("BuildHeadroomAndScore exposed the legacy free-slot estimate: %v", *h.FreeSlots)
	}
	score = ApplyFreeSlots(h, score, 4)
	if h.FreeSlots == nil || *h.FreeSlots != 4 || score.FreeSlots() != 4 {
		t.Fatalf("ApplyFreeSlots = headroom %v score %d, want 4", h.FreeSlots, score.FreeSlots())
	}
	score = ApplyFreeSlots(h, score, -3)
	if h.FreeSlots == nil || *h.FreeSlots != 0 || score.FreeSlots() != 0 {
		t.Fatalf("negative slots were not clamped: headroom %v score %d", h.FreeSlots, score.FreeSlots())
	}
}

func TestRecommendationOrderKeepsLegacyRatioInShadow(t *testing.T) {
	hIdle, sIdle := BuildHeadroomAndScore("idle", 15*giB, 32*giB, nil, nil, "/", intPtr(6), 0, 8, f64(0.5))
	hHeavy, sHeavy := BuildHeadroomAndScore("heavy", 20*giB, 32*giB, nil, nil, "/", intPtr(1), 0, 8, f64(6.0))
	recs := BuildRecommendations([]RecommendationInput{
		NewRecommendationInput("idle", "Idle", false, hIdle, sIdle, nil),
		NewRecommendationInput("heavy", "Heavy", false, hHeavy, sHeavy, nil),
	}, i18n.En)
	if len(recs) < 2 || recs[0].MachineID != "heavy" || recs[1].MachineID != "idle" {
		t.Fatalf("shadow recommendation order = [%s %s], want heavy then idle", recs[0].MachineID, recs[1].MachineID)
	}
}

func TestBuildRecommendationsAndAutoSelectionReason(t *testing.T) {
	hBest, sBest := BuildHeadroomAndScore("worker-a", 24*giB, 32*giB, i64(240*giB), i64(500*giB), "/", intPtr(1), 0, 8, f64(1.2))
	hLowDisk, sLowDisk := BuildHeadroomAndScore("worker-b", 48*giB, 64*giB, i64(6*giB), i64(100*giB), "/workspace", intPtr(0), 0, 16, f64(0.4))
	recs := BuildRecommendations([]RecommendationInput{
		NewRecommendationInput("offline-c", "Offline C", false, nil, nil, []Hit{NewHit("offline", nil)}),
		NewRecommendationInput("worker-b", "Worker B", false, hLowDisk, sLowDisk, nil),
		NewRecommendationInput("worker-a", "Worker A", false, hBest, sBest, nil),
	}, i18n.En)

	if len(recs) != 3 {
		t.Fatalf("len(recs) = %d, want 3", len(recs))
	}
	if recs[0].MachineID != "worker-a" || !recs[0].Eligible || recs[0].Rank != 1 {
		t.Fatalf("rank 1 = %+v, want eligible worker-a", recs[0])
	}
	for _, want := range []string{"24.0 GiB free RAM", "240.0 GiB free disk", "1 active", "load 1.2/8 cores"} {
		if !strings.Contains(recs[0].Summary, want) {
			t.Fatalf("rank 1 summary %q missing %q", recs[0].Summary, want)
		}
	}
	if recs[1].MachineID != "worker-b" || !recs[1].Eligible || recs[1].Rank != 2 {
		t.Fatalf("rank 2 = %+v, want eligible worker-b", recs[1])
	}
	if recs[2].MachineID != "offline-c" || recs[2].Eligible || recs[2].Rank != 0 || len(recs[2].Exclusions) != 1 || recs[2].Exclusions[0].Key != "offline" || recs[2].Exclusions[0].Args != nil {
		t.Fatalf("ineligible entry = %+v", recs[2])
	}

	typedRecs := BuildRecommendations([]RecommendationInput{
		NewRecommendationInput("busy-d", "Busy D", false, nil, nil, []Hit{
			NewHit("assistant-tasks.admission_disk", i18n.Args{"mount": "/workspace", "free": "6.0 GiB", "limit": "10.0 GiB"}),
			NewHit("assistant-tasks.admission_load", i18n.Args{"load": "9.2", "cores": 4, "multiplier": 2.0}),
			NewHit("launcher_unhealthy", i18n.Args{"launcher": "fast", "kind": "quota"}),
		}),
	}, i18n.En)
	if len(typedRecs) != 1 || len(typedRecs[0].Exclusions) != 3 {
		t.Fatalf("typed exclusions = %+v", typedRecs)
	}
	diskEx := typedRecs[0].Exclusions[0]
	if diskEx.Args == nil || diskEx.Args.Mount != "/workspace" || diskEx.Args.Free != "6.0 GiB" || diskEx.Args.Limit != "10.0 GiB" {
		t.Fatalf("disk exclusion args = %+v", diskEx.Args)
	}
	loadEx := typedRecs[0].Exclusions[1]
	if loadEx.Args == nil || loadEx.Args.Load != "9.2" || loadEx.Args.Cores == nil || *loadEx.Args.Cores != 4 || loadEx.Args.Multiplier == nil || *loadEx.Args.Multiplier != 2.0 {
		t.Fatalf("load exclusion args = %+v", loadEx.Args)
	}
	healthEx := typedRecs[0].Exclusions[2]
	if healthEx.Args == nil || healthEx.Args.Launcher != "fast" || healthEx.Args.HealthReason != "quota" {
		t.Fatalf("launcher_unhealthy args = %+v", healthEx.Args)
	}
	raw, err := json.Marshal(typedRecs[0].Exclusions)
	if err != nil {
		t.Fatalf("marshal exclusions: %v", err)
	}
	var decoded []assistantwire.MachinePlacementExclusion
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal exclusions: %v", err)
	}
	if len(decoded) != 3 || decoded[0].Args == nil || decoded[0].Args.Mount != "/workspace" || decoded[2].Args == nil || decoded[2].Args.HealthReason != "quota" {
		t.Fatalf("round-trip exclusions = %+v (json=%s)", decoded, string(raw))
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		normal := FormatAutoSelectionReason(lang, hBest)
		if !strings.Contains(normal, "24.0 GiB") || !strings.Contains(normal, "240.0 GiB") {
			t.Fatalf("lang=%s normal auto reason missing metrics: %q", lang, normal)
		}
	}

	// Without headroom figures the reason is the catalog's bare wording, in the reader's language.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		want := i18n.T(lang, "assistant-tasks.placement_auto_selected_bare")
		if got := FormatAutoSelectionReason(lang, nil); got != want || strings.Contains(got, "hub") {
			t.Fatalf("lang=%s bare auto reason = %q, want %q", lang, got, want)
		}
	}

	noDisk := &assistantwire.MachinePlacementHeadroom{
		MemoryAvailableBytes: i64(12 * giB),
		WorkingAgents:        intPtr(0),
	}
	got := FormatAutoSelectionReason(i18n.En, noDisk)
	if !strings.Contains(got, "12.0 GiB free RAM") || !strings.Contains(got, "0 active") || strings.Contains(got, "disk") {
		t.Fatalf("no-disk auto reason = %q", got)
	}
}

func TestBuildScopedRecommendationsRedactsAdmissionProcsCount(t *testing.T) {
	headroom := &assistantwire.MachinePlacementHeadroom{
		MemoryAvailableBytes: i64(16 * giB),
		WorkingAgents:        intPtr(1),
	}
	inputs := []RecommendationInput{
		NewRecommendationInput("busy-host", "Busy Host", false, headroom, nil, []Hit{
			NewHit(admissionProcsKey, i18n.Args{"count": 7, "limit": 4}),
		}),
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		scoped := BuildScopedRecommendations(inputs, lang, true)
		if len(scoped) != 1 || scoped[0].Eligible || len(scoped[0].Exclusions) != 1 {
			t.Fatalf("lang=%s scoped = %+v", lang, scoped)
		}
		ex := scoped[0].Exclusions[0]
		if ex.Key != admissionProcsKey {
			t.Fatalf("lang=%s key = %q, want %q", lang, ex.Key, admissionProcsKey)
		}
		if ex.Args == nil || ex.Args.Count != nil || ex.Args.Limit != "4" {
			t.Fatalf("lang=%s scoped args = %+v, want nil count and limit 4", lang, ex.Args)
		}
		if strings.Contains(ex.Reason, "7") || strings.Contains(scoped[0].Summary, "7") {
			t.Fatalf("lang=%s scoped text leaked global count: reason=%q summary=%q", lang, ex.Reason, scoped[0].Summary)
		}
		if !strings.Contains(ex.Reason, "4") || strings.Contains(ex.Reason, "{") {
			t.Fatalf("lang=%s scoped reason = %q, want formatted limit 4 without placeholders", lang, ex.Reason)
		}

		unscoped := BuildScopedRecommendations(inputs, lang, false)
		if len(unscoped) != 1 || unscoped[0].Eligible || len(unscoped[0].Exclusions) != 1 {
			t.Fatalf("lang=%s unscoped = %+v", lang, unscoped)
		}
		uex := unscoped[0].Exclusions[0]
		if uex.Args == nil || uex.Args.Count == nil || *uex.Args.Count != 7 || uex.Args.Limit != "4" {
			t.Fatalf("lang=%s unscoped args = %+v, want count=7 limit=4", lang, uex.Args)
		}
		if !strings.Contains(uex.Reason, "7") || !strings.Contains(uex.Reason, "4") {
			t.Fatalf("lang=%s unscoped reason = %q, want count 7 and limit 4", lang, uex.Reason)
		}
	}

	noLimit := BuildScopedRecommendations([]RecommendationInput{
		NewRecommendationInput("busy-nolim", "Busy NoLimit", false, headroom, nil, []Hit{
			NewHit(admissionProcsKey, i18n.Args{"count": 7}),
		}),
	}, i18n.En, true)
	if len(noLimit) != 1 || len(noLimit[0].Exclusions) != 1 {
		t.Fatalf("no-limit scoped = %+v", noLimit)
	}
	if noLimit[0].Exclusions[0].Args != nil || strings.Contains(noLimit[0].Exclusions[0].Reason, "7") || strings.Contains(noLimit[0].Exclusions[0].Reason, "{") {
		t.Fatalf("no-limit exclusion = %+v", noLimit[0].Exclusions[0])
	}

	if got := ResolveWorkingCount(nil, 5, true, intPtr(5), true); got != nil {
		t.Fatalf("ResolveWorkingCount(excludeSpaces=true, summary=nil) = %v, want nil", *got)
	}
	if got := ResolveWorkingCount(nil, 0, false, intPtr(5), false); got == nil || *got != 5 {
		t.Fatalf("ResolveWorkingCount(excludeSpaces=false, claudeProcs=5) = %v, want 5", got)
	}
}

func adaptiveScore(t *testing.T, id string, totalGiB, availGiB int64, diskGiB int64, active, cores int, load1, swapFactor float64, osName string, freeSlots int) CandidateScore {
	t.Helper()
	s, ok := ScoreCandidate(id, availGiB*giB, i64(diskGiB*giB), active, f64(load1), cores)
	if !ok {
		t.Fatalf("unexpected invalid score for %s", id)
	}
	return s.WithFreeSlots(freeSlots).WithAdaptiveFacts(totalGiB*giB, swapFactor, osName)
}

func rankAdaptiveIDs(scores []CandidateScore, mode, workload string, cfg assistantwire.AdaptivePlacementConfig) []string {
	cp := slices.Clone(scores)
	SortRankedCandidates(cp, mode, workload, cfg, func(s *CandidateScore) *CandidateScore { return s })
	out := make([]string, len(cp))
	for i := range cp {
		out[i] = cp[i].MachineID()
	}
	return out
}

func TestAdaptivePlacementHeterogeneousClusters(t *testing.T) {
	zeroCfg := assistantwire.AdaptivePlacementConfig{Enabled: true}
	modes := []string{admissionline.DynamicSlotsShadow, admissionline.DynamicSlotsOn}

	// 1. Single-host clusters (8G Linux, 16G Linux, 48G Mac): never deadlocked across heavy, standard, light.
	for _, host := range []struct {
		name      string
		osName    string
		totalGiB  int64
		availGiB  int64
		freeSlots int
	}{
		{"single-8g", "linux", 8, 6, 1},
		{"single-16g", "linux", 16, 12, 2},
		{"single-48g-mac", "darwin", 48, 36, 4},
	} {
		for _, wl := range []string{loadadmit.WorkloadHeavy, loadadmit.WorkloadStandard, loadadmit.WorkloadLight} {
			s := []CandidateScore{adaptiveScore(t, host.name, host.totalGiB, host.availGiB, 200, 0, 8, 0.5, 1.0, host.osName, host.freeSlots)}
			ApplyAdaptiveScores(s, wl, zeroCfg)
			if s[0].AdaptiveTier() != 0 {
				t.Fatalf("%s (%s) adaptiveTier = %d, want 0", host.name, wl, s[0].AdaptiveTier())
			}
			for _, mode := range modes {
				if got := rankAdaptiveIDs(s, mode, wl, zeroCfg); len(got) != 1 || got[0] != host.name {
					t.Fatalf("%s (%s, %s) ranked = %v, want [%s]", host.name, wl, mode, got, host.name)
				}
			}
		}
	}

	// 2. Heterogeneous clusters: 8G+16G, 16G+32G, 16G+64G, and 16G Linux + 48G Mac.
	for _, cluster := range []struct {
		name       string
		smallID    string
		smallOS    string
		smallTotal int64
		smallAvail int64
		smallSlots int
		largeID    string
		largeOS    string
		largeTotal int64
		largeAvail int64
		largeSlots int
		largeLoad  float64
	}{
		{"8G+16G", "host-8g", "linux", 8, 6, 1, "host-16g", "linux", 16, 12, 2, 1.0},
		{"16G+32G", "host-16g", "linux", 16, 11, 2, "host-32g", "linux", 32, 24, 3, 1.5},
		{"16G+64G", "host-16g", "linux", 16, 12, 2, "host-64g", "linux", 64, 48, 5, 2.0},
		{"16G-Linux+48G-Mac", "linux-16g", "linux", 16, 12, 2, "mac-48g", "darwin", 48, 36, 4, 9.6}, // 9.6/8 = 1.2 <= 1.5 macOS target
	} {
		t.Run(cluster.name, func(t *testing.T) {
			small := adaptiveScore(t, cluster.smallID, cluster.smallTotal, cluster.smallAvail, 200, 0, 8, 0.4, 1.0, cluster.smallOS, cluster.smallSlots)
			large := adaptiveScore(t, cluster.largeID, cluster.largeTotal, cluster.largeAvail, 200, 1, 8, cluster.largeLoad, 1.0, cluster.largeOS, cluster.largeSlots)
			pair := []CandidateScore{small, large}

			for _, mode := range modes {
				// heavy prefers the larger roomy host even when it has 1 active agent.
				if got := rankAdaptiveIDs(pair, mode, loadadmit.WorkloadHeavy, zeroCfg); got[0] != cluster.largeID {
					t.Fatalf("%s heavy (%s) = %v, want %s first", cluster.name, mode, got, cluster.largeID)
				}
				// light prefers the healthy smaller host, preserving the larger host's headroom.
				if got := rankAdaptiveIDs(pair, mode, loadadmit.WorkloadLight, zeroCfg); got[0] != cluster.smallID {
					t.Fatalf("%s light (%s) = %v, want %s first", cluster.name, mode, got, cluster.smallID)
				}
				// standard matches exact disabled/legacy ordering.
				stdOn := rankAdaptiveIDs(pair, mode, loadadmit.WorkloadStandard, zeroCfg)
				stdOff := rankAdaptiveIDs(pair, mode, loadadmit.WorkloadStandard, assistantwire.AdaptivePlacementConfig{})
				if !slices.Equal(stdOn, stdOff) {
					t.Fatalf("%s standard (%s) changed legacy order: on=%v off=%v", cluster.name, mode, stdOn, stdOff)
				}
			}

			// When large host is pressured (high load / swap / 0 free slots), heavy falls back cleanly to healthy small host.
			largeBusy := adaptiveScore(t, cluster.largeID, cluster.largeTotal, cluster.largeAvail, 200, 2, 8, 16.0, 0.6, cluster.largeOS, 0)
			for _, mode := range modes {
				if got := rankAdaptiveIDs([]CandidateScore{largeBusy, small}, mode, loadadmit.WorkloadHeavy, zeroCfg); got[0] != cluster.smallID {
					t.Fatalf("%s heavy fallback (%s) = %v, want healthy %s first", cluster.name, mode, got, cluster.smallID)
				}
			}

			// When small host is pressured (memory < 1/3 total, high load, swap pressure, or saturated ratio),
			// light falls back cleanly to the healthy large host.
			pressuredSmalls := []struct {
				reason string
				cand   CandidateScore
			}{
				{"low_memory_ratio", adaptiveScore(t, cluster.smallID, cluster.smallTotal, cluster.smallTotal/4, 200, 0, 8, 0.4, 1.0, cluster.smallOS, cluster.smallSlots)},
				{"high_load", adaptiveScore(t, cluster.smallID, cluster.smallTotal, cluster.smallAvail, 200, 0, 8, 12.0, 1.0, cluster.smallOS, cluster.smallSlots)},
				{"swap_pressure", adaptiveScore(t, cluster.smallID, cluster.smallTotal, cluster.smallAvail, 200, 0, 8, 0.4, 0.7, cluster.smallOS, cluster.smallSlots)},
				{"saturated_ratio", adaptiveScore(t, cluster.smallID, cluster.smallTotal, cluster.smallAvail, 200, 20, 8, 0.4, 1.0, cluster.smallOS, cluster.smallSlots)},
				{"zero_slots", adaptiveScore(t, cluster.smallID, cluster.smallTotal, cluster.smallAvail, 200, 0, 8, 0.4, 1.0, cluster.smallOS, 0)},
			}
			for _, p := range pressuredSmalls {
				for _, mode := range modes {
					if got := rankAdaptiveIDs([]CandidateScore{p.cand, large}, mode, loadadmit.WorkloadLight, zeroCfg); got[0] != cluster.largeID {
						t.Fatalf("%s light fallback on %s (%s) = %v, want %s first", cluster.name, p.reason, mode, got, cluster.largeID)
					}
				}
			}
		})
	}
}

func TestAdaptivePlacementOverridesBoundariesAndDisabledCompat(t *testing.T) {
	cfg := assistantwire.AdaptivePlacementConfig{
		Enabled:                  true,
		HeavyMinTotalBytes:       16 * giB,
		HeavyPreferredTotalBytes: 32 * giB,
	}

	// 1. 1-byte boundary on explicit heavy_preferred_total_bytes even when fleet RAM difference is < 25%.
	belowPref, ok := ScoreCandidate("below-pref", 16*giB, i64(200*giB), 0, f64(0.2), 8)
	if !ok {
		t.Fatal("expected valid candidate score")
	}
	belowPref = belowPref.WithFreeSlots(2).WithTotalMemory(32*giB - 1)
	exactPref, _ := ScoreCandidate("exact-pref", 14*giB, i64(200*giB), 1, f64(0.5), 8)
	exactPref = exactPref.WithFreeSlots(2).WithTotalMemory(32 * giB)
	gotBoundary := rankAdaptiveIDs([]CandidateScore{belowPref, exactPref}, admissionline.DynamicSlotsShadow, loadadmit.WorkloadHeavy, cfg)
	if gotBoundary[0] != "exact-pref" {
		t.Fatalf("explicit preferred_total 1-byte boundary order = %v, want exact-pref first", gotBoundary)
	}

	// 2. Switch disabled keeps 100% identical legacy order across all workloads.
	hNext, sNext := BuildHeadroomAndScore("tier-next", 14*giB, 16*giB, i64(200*giB), i64(500*giB), "/", intPtr(0), 0, 8, f64(0.2))
	hPref, sPref := BuildHeadroomAndScore("tier-pref", 12*giB, 32*giB, i64(200*giB), i64(500*giB), "/", intPtr(2), 0, 8, f64(1.0))
	disabledCfg := cfg
	disabledCfg.Enabled = false
	for _, wl := range []string{"", loadadmit.WorkloadLight, loadadmit.WorkloadStandard, loadadmit.WorkloadHeavy} {
		inputs := []RecommendationInput{
			NewRecommendationInput("tier-pref", "Pref", false, hPref, sPref, nil),
			NewRecommendationInput("tier-next", "Next", false, hNext, sNext, nil),
		}
		ApplyAdaptiveRecommendationInputs(inputs, wl, disabledCfg)
		recsOff := BuildRecommendations(inputs, i18n.En)
		if recsOff[0].MachineID != "tier-next" || recsOff[1].MachineID != "tier-pref" {
			t.Fatalf("disabled switch altered legacy order for %q: %+v", wl, recsOff)
		}
	}

	// 3. Preserve disk headroom tier (#1) and #36235 capability manifest match (#2) ahead of adaptive tier (#3)
	// for both heavy and light workloads.
	for _, wl := range []string{loadadmit.WorkloadHeavy, loadadmit.WorkloadLight} {
		lowDiskBig := adaptiveScore(t, "low-disk-big", 64, 32, 6, 0, 8, 0.1, 1.0, "linux", 4)
		healthySmall := adaptiveScore(t, "healthy-small", 16, 12, 200, 0, 8, 0.5, 1.0, "linux", 2)
		if got := rankAdaptiveIDs([]CandidateScore{lowDiskBig, healthySmall}, admissionline.DynamicSlotsOn, wl, cfg); got[0] != "healthy-small" {
			t.Fatalf("disk tier must outrank adaptive tier for %s: got %v", wl, got)
		}

		// Manifest-matched host must outrank unmatched host even when unmatched host is in preferred adaptive tier.
		matchedSmall := adaptiveScore(t, "matched-small", 16, 12, 200, 0, 8, 0.5, 1.0, "linux", 2).WithManifestMatch(true)
		unmatchedBig := adaptiveScore(t, "unmatched-big", 64, 48, 200, 0, 8, 0.1, 1.0, "linux", 4)
		if got := rankAdaptiveIDs([]CandidateScore{unmatchedBig, matchedSmall}, admissionline.DynamicSlotsOn, wl, cfg); got[0] != "matched-small" {
			t.Fatalf("manifest match (#36235) must outrank adaptive tier for %s: got %v", wl, got)
		}
		matchedBig := adaptiveScore(t, "matched-big", 64, 48, 200, 0, 8, 0.1, 1.0, "linux", 4).WithManifestMatch(true)
		unmatchedSmall := adaptiveScore(t, "unmatched-small", 16, 12, 200, 0, 8, 0.1, 1.0, "linux", 2)
		if got := rankAdaptiveIDs([]CandidateScore{unmatchedSmall, matchedBig}, admissionline.DynamicSlotsShadow, wl, cfg); got[0] != "matched-big" {
			t.Fatalf("manifest match (#36235) must outrank light small-host preference for %s: got %v", wl, got)
		}
	}

	// 4. Fallback: when preferred host is excluded for current headroom, eligible next-tier host wins.
	inputsFallback := []RecommendationInput{
		NewRecommendationInput("tier-pref", "Pref", false, hPref, nil, []Hit{NewHit(loadadmit.MemoryReserveKey, i18n.Args{
			"available": "7.0 GiB", "limit": "2.0 GiB", "reserved": "0 B", "budget": "8.0 GiB",
		})}),
		NewRecommendationInput("tier-next", "Next", false, hNext, sNext, nil),
	}
	ApplyAdaptiveRecommendationInputs(inputsFallback, loadadmit.WorkloadHeavy, cfg)
	recsFallback := BuildRecommendations(inputsFallback, i18n.En)
	if !recsFallback[0].Eligible || recsFallback[0].MachineID != "tier-next" {
		t.Fatalf("fallback must select next tier when preferred tier lacks headroom: %+v", recsFallback)
	}
	if recsFallback[1].Eligible || recsFallback[1].MachineID != "tier-pref" || recsFallback[1].Exclusions[0].Key != loadadmit.MemoryReserveKey {
		t.Fatalf("excluded preferred host = %+v, want %s", recsFallback[1], loadadmit.MemoryReserveKey)
	}
}

func TestBuildDispatchRecommendationsAdaptiveWhitelistAndStaleSample(t *testing.T) {
	zeroCfg := assistantwire.AdaptivePlacementConfig{Enabled: true}
	minCfg := assistantwire.AdaptivePlacementConfig{
		Enabled:                  true,
		HeavyMinTotalBytes:       24 * giB,
		HeavyPreferredTotalBytes: 48 * giB,
	}
	snaps := []ResourceSnapshot{
		dispatchSnapshot("small-host", false, "online", "linux", "amd64"),
		dispatchSnapshot("mid-host", false, "online", "linux", "amd64"),
		dispatchSnapshot("big-host", false, "online", "linux", "amd64"),
		dispatchSnapshot("stale-host", false, "online", "linux", "amd64"),
	}

	makeReview := func(bigAvail int64, cfg assistantwire.AdaptivePlacementConfig, workload string) ResourceReviewFunc {
		return func(id string, _ *int, _ bool) ResourceReview {
			switch id {
			case "stale-host":
				return NewResourceReview(nil, nil, []Hit{NewHit("assistant-tasks.admission_stale", nil)})
			case "small-host":
				h, s := BuildHeadroomAndScore(id, 12*giB, 24*giB-1, i64(200*giB), i64(500*giB), "/", intPtr(0), 0, 8, f64(0.2))
				return NewResourceReview(h, s, nil)
			case "mid-host":
				h, s := BuildHeadroomAndScore(id, 16*giB, 24*giB, i64(200*giB), i64(500*giB), "/", intPtr(0), 0, 8, f64(0.3))
				return NewResourceReview(h, s, nil)
			case "big-host":
				h, s := BuildHeadroomAndScore(id, bigAvail, 64*giB, i64(200*giB), i64(500*giB), "/", intPtr(2), 0, 16, f64(1.0))
				pol := loadadmit.NewMemoryPolicy(2*giB, workload, nil, 0, 0).WithAdaptivePlacement(cfg)
				facts, _ := loadadmit.AssembleResourceFacts("linux", 16, &proto.MetricSample{MemTotal: 64 * giB, MemUsed: 64*giB - bigAvail}, i64(200*giB), i64(500*giB), "/")
				vs := loadadmit.CoreViolations(facts, 2*giB, 20, 4.0, 80.0, 0, 2, true, pol)
				if len(vs) > 0 {
					var hits []Hit
					for _, v := range vs {
						hits = append(hits, NewHit(v.Key(), v.Args()))
					}
					return NewResourceReview(h, nil, hits)
				}
				return NewResourceReview(h, s, nil)
			default:
				return NewResourceReview(nil, nil, []Hit{NewHit("no_resources", nil)})
			}
		}
	}

	// 1. Zero-config adaptive placement: heavy picks big-host (64 GiB); light picks healthy smaller host (mid-host,
	// preserving big-host headroom); stale-host keeps exact admission_stale.
	hooksZero := dispatchHooks().WithAdaptivePlacement(zeroCfg)
	respHeavyZero := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Workload: "heavy"}, i18n.En, false, makeReview(24*giB, zeroCfg, "heavy"), hooksZero)
	if respHeavyZero.AutoMachineID != "big-host" {
		t.Fatalf("zero-config adaptive heavy auto = %q, want big-host (%+v)", respHeavyZero.AutoMachineID, respHeavyZero)
	}
	respLightZero := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Workload: "light"}, i18n.En, false, makeReview(48*giB, zeroCfg, "light"), hooksZero)
	if respLightZero.AutoMachineID == "big-host" || respLightZero.AutoMachineID == "" {
		t.Fatalf("zero-config adaptive light auto = %q, want healthy non-large host (%+v)", respLightZero.AutoMachineID, respLightZero)
	}
	staleRec := dispatchRec(t, respHeavyZero, "stale-host")
	if staleRec.Eligible || len(staleRec.Exclusions) != 1 || staleRec.Exclusions[0].Key != "assistant-tasks.admission_stale" {
		t.Fatalf("stale-host must keep exact admission_stale exclusion: %+v", staleRec)
	}

	// 2. Explicit min_total_bytes 1-byte boundary + proportional heavy headroom 1-byte boundary (2 GiB floor + 8 GiB = 10 GiB).
	hooksMin := dispatchHooks().WithAdaptivePlacement(minCfg)
	respMin := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Workload: "heavy"}, i18n.En, false, makeReview(10*giB, minCfg, "heavy"), hooksMin)
	if respMin.AutoMachineID != "big-host" {
		t.Fatalf("heavy at exact 10 GiB headroom auto = %q, want big-host (%+v)", respMin.AutoMachineID, respMin)
	}
	dispatchExclusion(t, dispatchRec(t, respMin, "small-host"), loadadmit.MemoryTotalKey)

	respFallback := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Workload: "heavy"}, i18n.En, false, makeReview(10*giB-1, minCfg, "heavy"), hooksMin)
	if respFallback.AutoMachineID != "mid-host" {
		t.Fatalf("fallback heavy auto = %q, want mid-host (%+v)", respFallback.AutoMachineID, respFallback)
	}
	dispatchExclusion(t, dispatchRec(t, respFallback, "big-host"), loadadmit.MemoryReserveKey)
	dispatchExclusion(t, dispatchRec(t, respFallback, "small-host"), loadadmit.MemoryTotalKey)

	// 3. Explicit candidate_machines whitelist MUST NOT bypass admission or downgrade heavy to standard.
	respWhitelist := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{
		Workload:          "heavy",
		CandidateMachines: []string{"small-host", "stale-host", "big-host"},
	}, i18n.En, false, makeReview(10*giB-1, minCfg, "heavy"), hooksMin)
	if respWhitelist.AutoMachineID != "" {
		t.Fatalf("candidate_machines must not bypass admission or downgrade heavy: got %+v", respWhitelist)
	}
	dispatchExclusion(t, dispatchRec(t, respWhitelist, "small-host"), loadadmit.MemoryTotalKey)
	dispatchExclusion(t, dispatchRec(t, respWhitelist, "big-host"), loadadmit.MemoryReserveKey)
	dispatchExclusion(t, dispatchRec(t, respWhitelist, "stale-host"), "assistant-tasks.admission_stale")
	dispatchExclusion(t, dispatchRec(t, respWhitelist, "mid-host"), "not_candidate")

	// 4. Switch disabled keeps exact legacy ordering and allows small-host without heavy total-memory rejection.
	disabled := minCfg
	disabled.Enabled = false
	hooksOff := dispatchHooks().WithAdaptivePlacement(disabled)
	respOff := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{Workload: "heavy"}, i18n.En, false, makeReview(24*giB, disabled, "heavy"), hooksOff)
	if respOff.AutoMachineID != "mid-host" {
		t.Fatalf("disabled switch auto = %q, want legacy mid-host (%+v)", respOff.AutoMachineID, respOff)
	}
	if !dispatchRec(t, respOff, "small-host").Eligible {
		t.Fatalf("disabled switch must not apply heavy_min_total_bytes to small-host: %+v", dispatchRec(t, respOff, "small-host"))
	}
}

func TestRapidAdaptiveRankingPermutationInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 10).Draw(rt, "n")
		workloads := []string{loadadmit.WorkloadLight, loadadmit.WorkloadStandard, loadadmit.WorkloadHeavy}
		workload := workloads[rapid.IntRange(0, len(workloads)-1).Draw(rt, "workload")]
		modes := []string{admissionline.DynamicSlotsShadow, admissionline.DynamicSlotsOn}
		mode := modes[rapid.IntRange(0, len(modes)-1).Draw(rt, "mode")]

		var minTotal, prefTotal, minHeadroom int64
		if rapid.Bool().Draw(rt, "has_min_total") {
			minTotal = rapid.Int64Range(1*giB, 32*giB).Draw(rt, "min_total")
		}
		if rapid.Bool().Draw(rt, "has_pref") {
			prefTotal = rapid.Int64Range(minTotal, max(minTotal, 64*giB)).Draw(rt, "pref_total")
		}
		if rapid.Bool().Draw(rt, "has_headroom") {
			minHeadroom = rapid.Int64Range(1*giB, 12*giB).Draw(rt, "min_headroom")
		}
		cfg := assistantwire.AdaptivePlacementConfig{
			Enabled:                  rapid.Bool().Draw(rt, "enabled"),
			HeavyMinTotalBytes:       minTotal,
			HeavyPreferredTotalBytes: prefTotal,
			HeavyMinHeadroomBytes:    minHeadroom,
		}

		baseScores := make([]CandidateScore, 0, n)
		recInputs := make([]RecommendationInput, 0, n)
		osChoices := []string{"linux", "darwin"}
		for i := range n {
			id := fmt.Sprintf("node-%02d", i)
			memTotal := rapid.Int64Range(8*giB, 128*giB).Draw(rt, fmt.Sprintf("total_%d", i))
			avail := rapid.Int64Range(1*giB, memTotal).Draw(rt, fmt.Sprintf("avail_%d", i))
			var diskFree *int64
			if rapid.Bool().Draw(rt, fmt.Sprintf("has_disk_%d", i)) {
				df := rapid.Int64Range(1*giB, 500*giB).Draw(rt, fmt.Sprintf("disk_%d", i))
				diskFree = &df
			}
			active := rapid.IntRange(0, 12).Draw(rt, fmt.Sprintf("active_%d", i))
			cores := rapid.IntRange(2, 64).Draw(rt, fmt.Sprintf("cores_%d", i))
			load := rapid.Float64Range(0, float64(cores)*2).Draw(rt, fmt.Sprintf("load_%d", i))
			freeSlots := rapid.IntRange(0, 16).Draw(rt, fmt.Sprintf("slots_%d", i))
			swapFactor := rapid.Float64Range(0, 1).Draw(rt, fmt.Sprintf("swap_%d", i))
			osName := osChoices[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("os_%d", i))]
			manifestOK := rapid.Bool().Draw(rt, fmt.Sprintf("manifest_%d", i))

			base, ok := ScoreCandidate(id, avail, diskFree, active, &load, cores)
			if !ok {
				rt.Fatalf("unexpected invalid score for %s", id)
			}
			base = base.WithFreeSlots(freeSlots).WithAdaptiveFacts(memTotal, swapFactor, osName).WithManifestMatch(manifestOK)
			baseScores = append(baseScores, base)

			h := &assistantwire.MachinePlacementHeadroom{
				MemoryAvailableBytes: &avail,
				MemoryTotalBytes:     &memTotal,
				DiskFreeBytes:        diskFree,
			}
			cp := base
			recInputs = append(recInputs, NewRecommendationInput(id, id, i == 0, h, &cp, nil))
		}

		// Score original and verify strict weak ordering (reflexivity, antisymmetry, transitivity).
		scoredOrig := slices.Clone(baseScores)
		ApplyAdaptiveScores(scoredOrig, workload, cfg)
		for i := range scoredOrig {
			if CompareScoresForMode(mode, scoredOrig[i], scoredOrig[i]) != 0 {
				rt.Fatalf("non-reflexive comparison for %+v", scoredOrig[i])
			}
			for j := i + 1; j < len(scoredOrig); j++ {
				ab := CompareScoresForMode(mode, scoredOrig[i], scoredOrig[j])
				ba := CompareScoresForMode(mode, scoredOrig[j], scoredOrig[i])
				if ab != -ba {
					rt.Fatalf("antisymmetry violated: cmp(%s,%s)=%d cmp(%s,%s)=%d",
						scoredOrig[i].MachineID(), scoredOrig[j].MachineID(), ab, scoredOrig[j].MachineID(), scoredOrig[i].MachineID(), ba)
				}
				for k := j + 1; k < len(scoredOrig); k++ {
					bc := CompareScoresForMode(mode, scoredOrig[j], scoredOrig[k])
					ac := CompareScoresForMode(mode, scoredOrig[i], scoredOrig[k])
					if ab < 0 && bc < 0 && ac >= 0 {
						rt.Fatalf("transitivity violated for (%s,%s,%s)", scoredOrig[i].MachineID(), scoredOrig[j].MachineID(), scoredOrig[k].MachineID())
					}
					if ab > 0 && bc > 0 && ac <= 0 {
						rt.Fatalf("reverse transitivity violated for (%s,%s,%s)", scoredOrig[i].MachineID(), scoredOrig[j].MachineID(), scoredOrig[k].MachineID())
					}
				}
			}
		}

		// Permute raw inputs with Fisher-Yates BEFORE adaptive scoring and assert identical sorted order.
		permBase := slices.Clone(baseScores)
		permRecs := slices.Clone(recInputs)
		for i := len(permBase) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("swap_%d", i))
			permBase[i], permBase[j] = permBase[j], permBase[i]
			permRecs[i], permRecs[j] = permRecs[j], permRecs[i]
		}

		sortedOrig := slices.Clone(baseScores)
		SortRankedCandidates(sortedOrig, mode, workload, cfg, func(s *CandidateScore) *CandidateScore { return s })
		SortRankedCandidates(permBase, mode, workload, cfg, func(s *CandidateScore) *CandidateScore { return s })
		for i := range sortedOrig {
			if sortedOrig[i].MachineID() != permBase[i].MachineID() {
				rt.Fatalf("permutation changed sorted order at %d: orig=%s perm=%s", i, sortedOrig[i].MachineID(), permBase[i].MachineID())
			}
		}

		recsInA := slices.Clone(recInputs)
		recsInB := slices.Clone(permRecs)
		ApplyAdaptiveRecommendationInputs(recsInA, workload, cfg)
		ApplyAdaptiveRecommendationInputs(recsInB, workload, cfg)
		recsA := BuildRecommendations(recsInA, i18n.En)
		recsB := BuildRecommendations(recsInB, i18n.En)
		for i := range recsA {
			if recsA[i].MachineID != recsB[i].MachineID {
				rt.Fatalf("permutation changed BuildRecommendations order at %d: %s vs %s", i, recsA[i].MachineID, recsB[i].MachineID)
			}
		}

		// When disabled or standard workload, order must match exact legacy ranking.
		if !cfg.Enabled || workload == loadadmit.WorkloadStandard {
			legacy := slices.Clone(baseScores)
			slices.SortFunc(legacy, func(a, b CandidateScore) int { return CompareScoresForMode(mode, a, b) })
			for i := range sortedOrig {
				if sortedOrig[i].MachineID() != legacy[i].MachineID() {
					rt.Fatalf("disabled/standard adaptive placement altered legacy ranking at %d: got=%s want=%s",
						i, sortedOrig[i].MachineID(), legacy[i].MachineID())
				}
			}
		}
	})
}

func TestRapidAdaptiveLightPreservesLargeHostHeadroom(t *testing.T) {
	zeroCfg := assistantwire.AdaptivePlacementConfig{Enabled: true}
	modes := []string{admissionline.DynamicSlotsShadow, admissionline.DynamicSlotsOn}
	osChoices := []string{"linux", "darwin"}

	rapid.Check(t, func(rt *rapid.T) {
		mode := modes[rapid.IntRange(0, len(modes)-1).Draw(rt, "mode")]
		manifestMatched := rapid.Bool().Draw(rt, "manifest_matched")
		// Build a guaranteed heterogeneous fleet: minTotal in [8..32] GiB, maxTotal >= 2*minTotal.
		minTotal := rapid.Int64Range(8*giB, 32*giB).Draw(rt, "min_total")
		maxTotal := rapid.Int64Range(minTotal*2, 128*giB).Draw(rt, "max_total")
		upperThreshold := minTotal + (maxTotal-minTotal)/2

		nSmall := rapid.IntRange(1, 4).Draw(rt, "n_small")
		nLarge := rapid.IntRange(1, 4).Draw(rt, "n_large")
		allSmallPressured := rapid.Bool().Draw(rt, "all_small_pressured")

		scores := make([]CandidateScore, 0, nSmall+nLarge)
		healthySmallIDs := map[string]bool{}
		healthyLargeIDs := map[string]bool{}

		for i := range nSmall {
			id := fmt.Sprintf("small-%02d", i)
			tot := minTotal
			if i > 0 && upperThreshold-1 > minTotal {
				tot = rapid.Int64Range(minTotal, upperThreshold-1).Draw(rt, fmt.Sprintf("small_tot_%d", i))
			}
			osName := osChoices[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("small_os_%d", i))]
			cores := rapid.IntRange(4, 16).Draw(rt, fmt.Sprintf("small_cores_%d", i))
			disk := int64(200 * giB)
			healthy := !allSmallPressured && (i == 0 || rapid.Bool().Draw(rt, fmt.Sprintf("small_healthy_%d", i)))
			var avail int64
			var active, freeSlots int
			var load1, swapFactor float64
			if healthy {
				minHealthyAvail := tot/3 + 1
				avail = rapid.Int64Range(minHealthyAvail, tot).Draw(rt, fmt.Sprintf("small_avail_%d", i))
				active = 0
				freeSlots = rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("small_slots_%d", i))
				load1 = rapid.Float64Range(0, float64(cores)*0.8).Draw(rt, fmt.Sprintf("small_load_%d", i))
				swapFactor = 1.0
				healthySmallIDs[id] = true
			} else {
				// Inject at least one concrete pressure condition.
				avail = rapid.Int64Range(1*giB, max(1*giB, tot/4)).Draw(rt, fmt.Sprintf("small_low_avail_%d", i))
				active = rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("small_act_%d", i))
				freeSlots = rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("small_pslots_%d", i))
				load1 = rapid.Float64Range(0, float64(cores)*2).Draw(rt, fmt.Sprintf("small_pload_%d", i))
				swapFactor = rapid.Float64Range(0.2, 0.9).Draw(rt, fmt.Sprintf("small_pswap_%d", i))
			}
			s, ok := ScoreCandidate(id, avail, &disk, active, &load1, cores)
			if !ok {
				rt.Fatalf("invalid small score for %s", id)
			}
			scores = append(scores, s.WithFreeSlots(freeSlots).WithAdaptiveFacts(tot, swapFactor, osName).WithManifestMatch(manifestMatched))
		}

		for i := range nLarge {
			id := fmt.Sprintf("large-%02d", i)
			tot := maxTotal
			if i > 0 && maxTotal > upperThreshold {
				tot = rapid.Int64Range(upperThreshold, maxTotal).Draw(rt, fmt.Sprintf("large_tot_%d", i))
			}
			osName := osChoices[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("large_os_%d", i))]
			cores := rapid.IntRange(8, 64).Draw(rt, fmt.Sprintf("large_cores_%d", i))
			disk := int64(500 * giB)
			// At least large-0 is guaranteed healthy and roomy so fallback always has a valid large host.
			avail := rapid.Int64Range(tot/2, tot).Draw(rt, fmt.Sprintf("large_avail_%d", i))
			freeSlots := rapid.IntRange(2, 16).Draw(rt, fmt.Sprintf("large_slots_%d", i))
			load1 := rapid.Float64Range(0, float64(cores)*0.5).Draw(rt, fmt.Sprintf("large_load_%d", i))
			s, ok := ScoreCandidate(id, avail, &disk, 0, &load1, cores)
			if !ok {
				rt.Fatalf("invalid large score for %s", id)
			}
			healthyLargeIDs[id] = true
			scores = append(scores, s.WithFreeSlots(freeSlots).WithAdaptiveFacts(tot, 1.0, osName).WithManifestMatch(manifestMatched))
		}

		// Shuffle candidate order before sorting to verify order independence simultaneously.
		for i := len(scores) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("perm_%d", i))
			scores[i], scores[j] = scores[j], scores[i]
		}

		SortRankedCandidates(scores, mode, loadadmit.WorkloadLight, zeroCfg, func(s *CandidateScore) *CandidateScore { return s })
		winner := scores[0].MachineID()
		if len(healthySmallIDs) > 0 {
			if !healthySmallIDs[winner] {
				rt.Fatalf("light workload (%s) picked %s instead of preserving large host headroom via healthy small host (winner=%+v)",
					mode, winner, scores[0])
			}
		} else {
			if !healthyLargeIDs[winner] {
				rt.Fatalf("light workload (%s) failed to fall back to healthy large host when all small hosts pressured: winner=%+v",
					mode, scores[0])
			}
		}
	})
}
