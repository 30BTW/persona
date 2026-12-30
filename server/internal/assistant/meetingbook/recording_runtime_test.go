package meetingbook

import (
	"errors"
	"testing"
)

// A request is admitted only while a run is open, and to that run.
func TestEnterNamesTheOpenRun(t *testing.T) {
	enter := func(rt *RecordingRuntime) (string, uint64, bool) {
		runID, generation, err := rt.Enter(t.Context())
		if err != nil && !errors.Is(err, ErrRecordingWriterUnavailable) {
			t.Fatal(err)
		}
		return runID, generation, err == nil
	}
	rt := NewRecordingRuntime(true, true, nil)
	if _, _, ok := enter(rt); ok {
		t.Error("admitted before any run")
	}
	rt.BindCandidateRun("run-1", 1, nil, func() bool { return true })
	if _, _, ok := enter(rt); ok {
		t.Error("admitted to a run that was not activated")
	}
	rt.SetCandidateReady("run-1", 1, true)
	if runID, generation, ok := enter(rt); !ok || runID != "run-1" || generation != 1 {
		t.Errorf("admitted %v to %q %d", ok, runID, generation)
	}
	rt.SetCandidateReady("run-1", 1, false)
	if _, _, ok := enter(rt); ok {
		t.Error("admitted to a run that ended")
	}
	for name, off := range map[string]*RecordingRuntime{"the module is off": NewRecordingRuntime(false, true, nil),
		"nothing supplies recording": NewRecordingRuntime(true, false, nil), "there is no runtime": nil} {
		off.BindCandidateRun("run-1", 1, nil, func() bool { return true })
		off.SetCandidateReady("run-1", 1, true)
		if _, _, ok := enter(off); ok || off.Ready() || off.Capture() != nil {
			t.Errorf("%s: admitted %v, ready %v, capture %v", name, ok, off.Ready(), off.Capture())
		}
	}
}

func TestRecordingC5dStaleRunCannotWrite(t *testing.T) {
	rt := NewRecordingRuntime(true, true, nil)
	rt.BindCandidateRun("run-1", 1, nil, func() bool { return true })
	rt.SetCandidateReady("run-1", 1, true)
	if !rt.Ready() {
		t.Fatal("current verified run is not ready")
	}
	rt.BindCandidateRun("run-1", 2, nil, func() bool { return true })
	if rt.Ready() {
		t.Fatal("a generation-only replacement inherited readiness")
	}
	rt.SetCandidateReady("run-1", 1, true)
	if rt.Ready() {
		t.Fatal("old generation opened a replacement that kept the same opaque run id")
	}
	rt.BindCandidateRun("run-2", 3, nil, func() bool { return true })
	if rt.Ready() {
		t.Fatal("new run identity inherited readiness")
	}
	rt.SetCandidateReady("run-1", 1, true)
	if rt.Ready() {
		t.Fatal("late old-generation callback opened the new run")
	}
	rt.SetCandidateReady("run-2", 3, true)
	if !rt.Ready() {
		t.Fatal("exact current run did not become ready")
	}
}
