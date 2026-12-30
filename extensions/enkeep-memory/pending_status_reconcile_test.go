package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestCorrectionListTotalEqualsStandingSentPlusBlocked(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, memsrc.StandingProfileNucleus4K)
	good := dispEntry("entry-good-pending", "2026-12-01")
	good.Status = entry.Candidate
	blocked := dispEntry("entry-blocked-pending", "2026-12-01")
	blocked.Status = entry.Candidate
	blocked.Flags = append(blocked.Flags, entry.PermissionGrantOrRelax)
	a, st := newDispositionApp(t, map[string]*entry.Entry{good.ID: good, blocked.ID: blocked})
	raw, err := a.correctionListTool(json.RawMessage(`{"state":"pending","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal([]byte(raw), &listed); err != nil {
		t.Fatal(err)
	}
	_, traces := a.exitTraces(st.S)
	sum := memsrc.SummarizePendingCorrections(st.S, traces)
	if listed.Total != sum.Total || sum.Total != sum.Sent+sum.Blocked {
		t.Fatalf("list=%d summary=%+v", listed.Total, sum)
	}
}

func TestDispositionDecideAndUndoChangeOnlyPendingSegment(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, memsrc.StandingProfileNucleus4K)
	e := dispEntry("entry-decide-roundtrip", "2026-12-01")
	e.Status = entry.Candidate
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	compile := func() bool {
		chosen, _ := memsrc.CompileResidentWithOptions(st.S, nil, 4096, memsrc.CompileOptions{
			StandingProfile: memsrc.StandingProfileNucleus4K, AsOfDay: "2026-12-30", UnifiedLine: true,
		})
		for _, c := range chosen {
			if c.ID == e.ID {
				return true
			}
		}
		return false
	}
	if !compile() {
		t.Fatal("pending correction missing before disposition")
	}
	out, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "synthetic destination"})
	if err != nil {
		t.Fatal(err)
	}
	if compile() {
		t.Fatal("decided correction remained in the pending segment")
	}
	opID, _ := out["op_id"].(string)
	if err := callUndo(a, opID); err != nil {
		t.Fatal(err)
	}
	if !compile() {
		t.Fatal("undone correction did not return to the pending segment")
	}
}

func TestOverviewPendingSummaryUsesEffectiveLiveDeltaState(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, memsrc.StandingProfileNucleus4K)
	old := dispEntry("entry-live-wrong", "2026-12-01")
	old.Status = entry.Candidate
	a, st := newDispositionApp(t, map[string]*entry.Entry{old.ID: old})
	appendDelta := func(ev store.LiveDeltaEvent) {
		t.Helper()
		if _, _, err := st.LiveDelta().Append(ev); err != nil {
			t.Fatal(err)
		}
	}
	markWrong := func(id string) {
		appendDelta(store.LiveDeltaEvent{
			Kind: store.LiveDeltaMarkWrong, At: "2026-12-30T12:04:00Z", Day: "2026-12-30",
			TargetIDs: []string{id}, EvidenceIDs: []string{id}, MarkedBy: "user", Reason: "synthetic wrong",
		})
	}
	markWrong(old.ID)
	observe := func(e *entry.Entry, at string) {
		t.Helper()
		appendDelta(store.LiveDeltaEvent{
			Kind: store.LiveDeltaFastObserve, At: at, Day: "2026-12-30",
			Entry: e, FastHot: true,
		})
	}
	fresh := dispEntry("entry-live-fresh", "2026-12-02")
	fresh.Status = entry.Candidate
	observe(fresh, "2026-12-30T12:01:00Z")

	overviewLine := func() string {
		t.Helper()
		var b strings.Builder
		a.writeV05OverviewStatus(&b)
		for _, part := range strings.Split(b.String(), "\n") {
			if strings.HasPrefix(part, "Pending corrections:") {
				return part
			}
		}
		t.Fatalf("pending status line missing")
		return ""
	}
	listIDs := func() []string {
		t.Helper()
		raw, err := a.correctionListTool(json.RawMessage(`{"state":"pending","limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		var listed struct {
			Items []struct {
				CorrectionID string `json:"correction_id"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(raw), &listed); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(listed.Items))
		for _, item := range listed.Items {
			ids = append(ids, item.CorrectionID)
		}
		slices.Sort(ids)
		return ids
	}
	standingIDs := func() []string {
		t.Helper()
		res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 500, AsOfDay: "2026-12-30"})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, e := range res.Entries {
			if e.Standing && strings.HasPrefix(e.Text, "[当场纠正]") { // i18n-ignore
				ids = append(ids, e.ID)
			}
		}
		slices.Sort(ids)
		return ids
	}
	overviewIDs := func() []string {
		t.Helper()
		a.memCacheMu.RLock()
		defer a.memCacheMu.RUnlock()
		var ids []string
		for _, c := range a.memCache.exitCands {
			if c.Pending {
				ids = append(ids, c.ID)
			}
		}
		slices.Sort(ids)
		return ids
	}
	assertIDs := func(label string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s pending IDs=%v, want %v", label, got, want)
		}
	}

	if line := overviewLine(); !strings.Contains(line, "total=1 sent=1 blocked=0") {
		t.Fatalf("initial pending status line=%q", line)
	}
	want := []string{fresh.ID}
	assertIDs("list", listIDs(), want)
	assertIDs("standing", standingIDs(), want)
	assertIDs("overview", overviewIDs(), want)

	staleEff := a.effectiveState(st.S)
	later := dispEntry("entry-live-later", "2026-12-03")
	later.Status = entry.Candidate
	observe(later, "2026-12-30T12:02:30Z")
	cands, _ := a.exitTracesOnEffective(staleEff)
	var staleIDs []string
	for _, c := range cands {
		if c.Pending {
			staleIDs = append(staleIDs, c.ID)
		}
	}
	slices.Sort(staleIDs)
	assertIDs("already-effective state", staleIDs, want)

	markWrong(fresh.ID)
	markWrong(later.ID)
	if line := overviewLine(); !strings.Contains(line, "total=0 sent=0 blocked=0") {
		t.Fatalf("after mark-wrong pending status line=%q", line)
	}
	assertIDs("list after mark-wrong", listIDs(), nil)
	assertIDs("standing after mark-wrong", standingIDs(), nil)
	assertIDs("overview after mark-wrong", overviewIDs(), nil)
}
