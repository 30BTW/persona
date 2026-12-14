package kbhistory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The paces kb.history's profiles and overrides in manager.json give (the assistant's TestHistoryConfigFromManagerJSON
// reads the file): a profile's defaults with the overrides over them, and slow_factor stretching every interval and
// rest. Moved here with the import (#14407).
func TestPaceFromManagerJSON(t *testing.T) {
	var h assistantwire.KBHistory
	raw := `{"enabled":true,"sources":{"zeta":{"profile":"standard","needs_search_index":false,"interval_seconds":[4,9]},"alpha":{"page_limit":5,"quiet_hours":2}}}`
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		t.Fatal(err)
	}
	z, a := PaceFor(h.Sources[0]), PaceFor(h.Sources[1])
	if z.Profile != "standard" || z.Interval != (assistantwire.KBRange{4, 9}) || h.Sources[0].SearchIndexNeeded() {
		t.Fatalf("zeta %+v", z)
	}
	if a.Profile != "careful" || a.PageLimit != 5 || a.QuietHours != (assistantwire.KBRange{2, 2}) || !h.Sources[1].SearchIndexNeeded() {
		t.Fatalf("alpha %+v", a)
	}
	// slow_factor stretches every interval and rest.
	var two assistantwire.KBHistory
	if err := json.Unmarshal([]byte(`{"sources":{"x":{"profile":"standard","slow_factor":2}}}`), &two); err != nil {
		t.Fatal(err)
	}
	if p := PaceFor(two.Sources[0]); p.Interval != (assistantwire.KBRange{6, 16}) || p.Rest != (assistantwire.KBRange{4, 20}) {
		t.Fatalf("slow factor %+v", p)
	}
	if Indexed(nil) { // not open: nothing says it has one (was in the assistant's TestHistoryWaitsForTheSearchIndexTheLaneBuilds)
		t.Fatal("no knowledge base, yet indexed")
	}
}

func TestNullStatusJSONAndReasonTextPreservation(t *testing.T) {
	data := t.TempDir()
	statusPath := historyStatusPath(data)
	if err := os.MkdirAll(filepath.Dir(statusPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statusPath, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadStatus(data); got == nil {
		t.Fatal("ReadStatus returned nil map for null status.json")
	}
	UpdateStatus(data, "lark", func(st *SourceStatus) {
		st.State = "running"
	})
	if got := ReadStatus(data)["lark"].State; got != "running" {
		t.Fatalf("UpdateStatus after null status.json: got %q, want running", got)
	}

	r := historyReason{
		Code: "source_stop",
		Args: map[string]string{"text": "clobbered"},
		Text: "rate limited",
	}
	if got := historyReasonText(i18n.En, r); got != "the source asked to stop: rate limited" {
		t.Fatalf("historyReasonText = %q, want %q", got, "the source asked to stop: rate limited")
	}
}

func TestSourceVerySlowThreshold(t *testing.T) {
	var cfg assistantwire.KBHistory
	if err := json.Unmarshal([]byte(`{"sources":{"alpha":{"very_slow_ms":12000},"beta":{}}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	src := cfg.Sources[0]
	if PaceFor(cfg.Sources[1]).VerySlow != 5*time.Second || localPaceFor(src).VerySlow != 15*time.Second {
		t.Fatal("override leaked to another source or the implicit local track")
	}
	ht := newHistoryTest(t, &fakeHistory{})
	now := ht.d.now()
	pc := newHistoryPacer(PaceFor(src), ht.d.rng, time.UTC, now, time.Time{})
	for _, seconds := range []time.Duration{6, 8, 12} {
		if v := pc.observe("history", "ok", seconds*time.Second, now); v.verySlow {
			t.Fatalf("%d seconds: %+v", seconds, v)
		}
	}
	if v := pc.observe("history", "ok", 12001*time.Millisecond, now); !v.verySlow || v.rest != 30*time.Minute || v.stop.Code != "" || v.note.Args["limit"] != "12000" {
		t.Fatalf("first breach: %+v", v)
	}
	if v := pc.observe("history", "ok", 13*time.Second, now.Add(31*time.Minute)); v.stop.Code != "very_slow_twice" {
		t.Fatalf("second breach: %+v", v)
	}
	pc.baseline[historyImageMethod] = 5 * time.Second
	if v := pc.observe(historyImageMethod, "ok", 14*time.Second, now.Add(32*time.Minute)); v.verySlow {
		t.Fatal("image baseline floor lost")
	}
}

func TestVerySlowReloadAtGate(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	ht.plan(true, nil)
	d := ht.d
	d.source = testSource
	pc := newHistoryPacer(PaceFor(ht.cfg.Sources[0]), d.rng, time.UTC, d.now(), time.Time{})
	d.remotePacer = pc
	if v := pc.observe("history", "ok", 6*time.Second, d.now()); !v.verySlow {
		t.Fatal("expected default threshold")
	}
	watch := pc.watchUntil
	for _, ms := range []int64{12000, 0} {
		ht.cfg.Sources[0].VerySlowMS = ms
		if err := d.gate(context.Background()); err != nil {
			t.Fatal(err)
		}
		if pc.watchUntil != watch || pc.pace.VerySlow != time.Duration(max(ms, 5000))*time.Millisecond {
			t.Fatalf("reload %d: threshold %v, watch %v", ms, pc.pace.VerySlow, pc.watchUntil)
		}
	}
	if v := pc.observe("history", "ok", 8*time.Second, d.now().Add(31*time.Minute)); v.stop.Code != "very_slow_twice" {
		t.Fatalf("reload cleared watch: %+v", v)
	}
}

func TestSlowFloorReloadAtGate(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	ht.plan(true, nil)
	d := ht.d
	d.source = testSource
	src := &ht.cfg.Sources[0]
	src.SlowFloorMS = 4000
	pc := newHistoryPacer(PaceFor(*src), d.rng, time.UTC, d.now(), time.Time{})
	d.remotePacer = pc
	if PaceFor(assistantwire.KBHistorySource{}).SlowFloor != 2*time.Second || localPaceFor(*src).SlowFloor != historyLocalSlowFloor {
		t.Fatal("floor leaked to another source or the implicit local track")
	}
	if v := pc.observe("history", "ok", 3*time.Second, d.now()); v.slow {
		t.Fatal("source floor ignored")
	}
	for _, ms := range []int64{1000, 0} {
		src.SlowFloorMS = ms
		if err := d.gate(context.Background()); err != nil {
			t.Fatal(err)
		}
		v := pc.observe("history", "ok", 1500*time.Millisecond, d.now())
		if v.slow != (ms != 0) || pc.mult != 2 {
			t.Fatalf("floor %d: %+v, multiplier %v", ms, v, pc.mult)
		}
	}
}

func TestDeferredPacing(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	now := ht.d.now()
	pc := newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})
	left := pc.batchLeft
	for range historyBaselineCalls {
		pc.observe("history", "deferred", time.Millisecond, now)
		pc.observe("history", "ok", time.Second, now)
	}
	if pc.batchLeft != left-2*historyBaselineCalls || pc.baseline["history"] != time.Second || pc.observe("history", "ok", 2500*time.Millisecond, now).slow {
		t.Fatalf("batch %d, baseline %v", pc.batchLeft, pc.baseline)
	}
	for i := 1; i <= 3; i++ {
		v := pc.observe("history", "deferred", 4*time.Second, now)
		if !v.slow || (i == 3 && (v.note.Code != "slow_repeated" || v.rest == 0)) {
			t.Fatalf("slow %d: %+v", i, v)
		}
	}
	pc.observe("history", "deferred", 6*time.Second, now)
	if v := pc.observe("history", "deferred", 6*time.Second, now.Add(31*time.Minute)); v.stop.Code != "very_slow_twice" {
		t.Fatalf("watch: %+v", v)
	}
}

func TestRemotePaceRecovery(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	now := ht.d.now()
	fresh := func() *historyPacer {
		return newHistoryPacer(historyProfile(historyProfileCareful), ht.d.rng, time.UTC, now, time.Time{})
	}
	pc := fresh()
	pc.mult = pc.maxMult()
	for i := 1; i <= 275; i++ {
		pc.observe("history", "ok", time.Second, now)
		if (i < 25 && pc.mult != 10) || (i == 25 && pc.mult != 8) || (i < 275 && pc.mult <= 1) || (i == 275 && pc.mult != 1) {
			t.Fatalf("call %d: multiplier %v", i, pc.mult)
		}
	}
	pc.mult = 10
	data, err := json.Marshal(pc.snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var ps historyPaceState
	if err := json.Unmarshal(data, &ps); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		idle       time.Duration
		mult, want float64
	}{
		{2*time.Hour - time.Second, 10, 10}, {2 * time.Hour, 10, 8}, {24 * time.Hour, 10, 8}, {2 * time.Hour, 1.1, 1},
	} {
		ps.Mult = tc.mult
		restored := fresh()
		restored.restore(ps, now.Add(tc.idle))
		again := fresh()
		again.restore(restored.snapshot(), now.Add(tc.idle))
		if restored.mult != tc.want || again.mult != tc.want {
			t.Fatalf("%+v: got %v then %v", tc, restored.mult, again.mult)
		}
	}
	var legacy historyPaceState
	if err := json.Unmarshal([]byte(`{"mult":10}`), &legacy); err != nil {
		t.Fatal(err)
	}
	old := fresh()
	old.restore(legacy, now)
	if old.mult != 10 {
		t.Fatalf("legacy multiplier %v", old.mult)
	}
}
