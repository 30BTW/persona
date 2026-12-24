package meetingbook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// These properties cover the durable writer-selection state machine used by SwitchWriter:
//
//  1. An absent or empty mode selects candidate; legacy and candidate are explicit choices and every other mode
//     fails closed.
//  2. A trial may quiesce only when the persisted effective mode equals the running writer. The revision read for
//     that comparison is the revision used by the final CAS.
//  3. Revision 0 inserts only an absent row; a positive revision updates only that exact row. A competing commit
//     between the read and the CAS therefore wins, and the trial must report failure without overwriting it.
//  4. A successful CAS persists the target, previous writer and directory, but leaves the old generation frozen
//     until a restart constructs the newly selected writer. Repeated requests fail closed and never silently resume.
const writerCASDirectory = "rapid-kb-directory"

type writerCASRow struct {
	found    bool
	revision int64
	setting  WriterSetting
}

func (r writerCASRow) effectiveMode() WriterMode {
	if !r.found || r.setting.Mode == "" {
		return WriterCandidate
	}
	return r.setting.Mode
}

type writerCASStore struct {
	mu sync.Mutex

	row               writerCASRow
	revisionReads     int
	compares          int
	casSuccesses      int
	casConflicts      int
	expectedRevisions []int64
}

var (
	_ WriterSettingReader = (*writerCASStore)(nil)
	_ WriterSettingStore  = (*writerCASStore)(nil)
)

func (s *writerCASStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != WriterSettingKey {
		return false, fmt.Errorf("unexpected setting key %q", key)
	}
	if !s.row.found {
		return false, nil
	}
	return true, s.decodeLocked(out)
}

func (s *writerCASStore) SettingWithRevision(_ context.Context, key string, out any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != WriterSettingKey {
		return 0, false, fmt.Errorf("unexpected setting key %q", key)
	}
	s.revisionReads++
	if !s.row.found {
		// Match db.SettingWithRevision: an absent row leaves the caller's initialized destination untouched.
		return 0, false, nil
	}
	if err := s.decodeLocked(out); err != nil {
		return s.row.revision, true, err
	}
	return s.row.revision, true, nil
}

func (s *writerCASStore) decodeLocked(out any) error {
	raw, err := json.Marshal(s.row.setting)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (s *writerCASStore) CompareSettingRevision(_ context.Context, key string, expected int64, value any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != WriterSettingKey {
		return 0, false, fmt.Errorf("unexpected setting key %q", key)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, false, err
	}
	var next WriterSetting
	if err := json.Unmarshal(raw, &next); err != nil {
		return 0, false, err
	}
	s.compares++
	s.expectedRevisions = append(s.expectedRevisions, expected)

	// Match compareSettingRevisionRow: expected 0 is an insert guarded by ON CONFLICT DO NOTHING; a nonzero
	// expectation is an UPDATE ... WHERE revision = expected. A conflict returns no new revision and writes nothing.
	matches := false
	if expected == 0 {
		matches = !s.row.found
	} else if expected > 0 {
		matches = s.row.found && s.row.revision == expected
	}
	if !matches {
		s.casConflicts++
		return 0, false, nil
	}
	if !s.row.found {
		s.row = writerCASRow{found: true, revision: 1, setting: next}
	} else {
		s.row.revision++
		s.row.setting = next
	}
	s.casSuccesses++
	return s.row.revision, true, nil
}

func (s *writerCASStore) forceWrite(mode WriterMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row.found {
		s.row.revision++
	} else {
		s.row.found = true
		s.row.revision = 1
	}
	s.row.setting = WriterSetting{Mode: mode}
}

func (s *writerCASStore) forceDelete() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row = writerCASRow{}
}

func (s *writerCASStore) snapshot() writerCASRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.row
}

func (s *writerCASStore) stats() (compares, successes, conflicts int, expected []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compares, s.casSuccesses, s.casConflicts, append([]int64(nil), s.expectedRevisions...)
}

type writerCASControl struct {
	mode    WriterMode
	active  int
	drains  int
	stops   int
	revokes int
	onDrain func()
	barrier *writerCASDrainBarrier
}

var _ WriterControl = (*writerCASControl)(nil)

type writerCASDrainBarrier struct {
	arrived chan struct{}
	release chan struct{}
}

func (c *writerCASControl) ActiveCount(context.Context) (int, error) { return c.active, nil }

func (c *writerCASControl) DrainWriter(context.Context) (DrainReceipt, error) {
	c.drains++
	if c.onDrain != nil {
		fn := c.onDrain
		c.onDrain = nil
		fn()
	}
	if c.barrier != nil {
		c.barrier.arrived <- struct{}{}
		<-c.barrier.release
	}
	return DrainReceipt{
		Mode: c.mode, Supported: true, Drained: true, SafeToCutover: true,
	}, nil
}

func (c *writerCASControl) StopWriter(context.Context, DrainReceipt) error {
	c.stops++
	return nil
}

func (c *writerCASControl) RevokeWriter(context.Context) error {
	c.revokes++
	return nil
}

func validWriterCASMode(mode WriterMode) bool {
	return mode == WriterLegacy || mode == WriterCandidate
}

func otherWriterCASMode(mode WriterMode) WriterMode {
	if mode == WriterLegacy {
		return WriterCandidate
	}
	return WriterLegacy
}

func drawWriterCASMode(t *rapid.T, label string, allowInvalid bool) WriterMode {
	choices := []WriterMode{WriterCandidate, WriterLegacy}
	if allowInvalid {
		choices = append(choices, "", WriterMode("not-a-writer"), WriterMode(" candidate"))
	}
	return rapid.SampledFrom(choices).Draw(t, label)
}

func drawWriterCASRow(t *rapid.T, label string, allowInvalid, allowZeroRevision bool) writerCASRow {
	kind := rapid.IntRange(0, 4).Draw(t, label+"Kind")
	switch kind {
	case 0:
		return writerCASRow{}
	case 1:
		return writerCASRow{found: true, revision: 1, setting: WriterSetting{Mode: ""}}
	case 2:
		return writerCASRow{found: true, revision: 1, setting: WriterSetting{Mode: WriterLegacy}}
	case 3:
		return writerCASRow{found: true, revision: 1, setting: WriterSetting{Mode: WriterCandidate}}
	default:
		mode := drawWriterCASMode(t, label+"Mode", allowInvalid)
		revision := int64(rapid.IntRange(1, 9).Draw(t, label+"Revision"))
		if allowZeroRevision && rapid.Bool().Draw(t, label+"ZeroRevision") {
			revision = 0
		}
		return writerCASRow{found: true, revision: revision, setting: WriterSetting{Mode: mode}}
	}
}

func newRunningWriterCASRuntime(mode WriterMode) (*RecordingRuntime, *writerCASControl) {
	rt := NewRecordingRuntime(true, mode, nil)
	rt.directoryID = writerCASDirectory
	ctl := &writerCASControl{mode: mode}
	rt.SetControl(ctl)
	rt.mu.Lock()
	rt.verified = true
	if mode == WriterCandidate {
		rt.runID = "rapid-candidate"
		rt.generation = 1
	}
	rt.ready = true
	rt.mu.Unlock()
	return rt, ctl
}

func restartWriterCASRuntime(store WriterSettingReader) (*RecordingRuntime, *writerCASControl, error) {
	setting, err := LoadWriterSetting(context.Background(), store)
	if err != nil {
		return nil, nil, err
	}
	rt, ctl := newRunningWriterCASRuntime(setting.Mode)
	return rt, ctl, nil
}

func writerCASFrozen(rt *RecordingRuntime) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.frozen
}

type writerCASTestReporter interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

func requireZeroWriterCASTrial(t writerCASTestReporter, out TrialResult) {
	t.Helper()
	if out.Mode != "" || out.Previous != "" || out.DirectoryID != "" || out.RestartRequired || out.SavedRevision != 0 {
		t.Fatalf("failed trial returned a result: %+v", out)
	}
}

// TestRapidWriterSettingResolution checks the startup/read half of the state machine for every persisted mode shape.
func TestRapidWriterSettingResolution(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		found := rapid.Bool().Draw(rt, "found")
		mode := drawWriterCASMode(rt, "storedMode", true)
		if rapid.Bool().Draw(rt, "arbitraryString") {
			mode = WriterMode(rapid.String().Draw(rt, "arbitraryMode"))
		}
		store := &writerCASStore{}
		if found {
			store.row = writerCASRow{
				found: true, revision: 3,
				setting: WriterSetting{Mode: mode, DirectoryID: writerCASDirectory},
			}
		}

		setting, err := LoadWriterSetting(context.Background(), store)
		wantMode := mode
		if !found || mode == "" {
			wantMode = WriterCandidate
		}
		if !found {
			if err != nil || setting.Mode != WriterCandidate {
				rt.Fatalf("absent row: setting=%+v err=%v, want candidate", setting, err)
			}
			return
		}
		if mode != "" && !validWriterCASMode(mode) {
			if !errors.Is(err, ErrRecordingSelectionInvalid) {
				rt.Fatalf("invalid mode %q: err=%v, want ErrRecordingSelectionInvalid", mode, err)
			}
			return
		}
		if err != nil || setting.Mode != wantMode {
			rt.Fatalf("mode %q: setting=%+v err=%v, want %q", mode, setting, err, wantMode)
		}
		if setting.DirectoryID != writerCASDirectory {
			rt.Fatalf("valid reload lost directory identity: %+v", setting)
		}

		loadedMode, err := LoadWriterMode(context.Background(), store)
		if err != nil || loadedMode != wantMode {
			rt.Fatalf("LoadWriterMode=%q, %v; want %q", loadedMode, err, wantMode)
		}
	})
}

func checkWriterCASTrialGuard(t writerCASTestReporter, before writerCASRow, selected, target WriterMode) {
	t.Helper()
	store := &writerCASStore{row: before}
	runtime, ctl := newRunningWriterCASRuntime(selected)
	ctl.active = 1

	reads0 := store.revisionReads
	compares0 := store.compares
	out, err := runtime.SwitchWriter(context.Background(), target, store)

	if !validWriterCASMode(target) {
		if !errors.Is(err, ErrRecordingSelectionInvalid) || store.revisionReads != reads0 {
			t.Fatalf("invalid target %q: err=%v reads delta=%d", target, err, store.revisionReads-reads0)
		}
	} else if target == selected {
		if !errors.Is(err, ErrRecordingSelectionInvalid) || store.revisionReads != reads0 {
			t.Fatalf("repeat of selected mode %q: err=%v reads delta=%d", target, err, store.revisionReads-reads0)
		}
	} else {
		if store.revisionReads != reads0+1 {
			t.Fatalf("revision reads=%d, want one", store.revisionReads-reads0)
		}
		if before.effectiveMode() != selected {
			if err == nil {
				t.Fatalf("stale running writer %q matched persisted effective %q", selected, before.effectiveMode())
			}
		} else if !errors.Is(err, ErrRecordingWriterFrozen) {
			t.Fatalf("active captures after matching selection: err=%v, want ErrRecordingWriterFrozen", err)
		}
	}
	if store.compares != compares0 || ctl.drains != 0 || ctl.stops != 0 {
		t.Fatalf("pre-quiesce rejection compared=%d drains=%d stops=%d", store.compares-compares0, ctl.drains, ctl.stops)
	}
	if !runtime.Ready() {
		t.Fatal("pre-quiesce rejection did not leave the running writer ready")
	}
	requireZeroWriterCASTrial(t, out)
}

// TestRapidWriterTrialGuardBeforeQuiesce crosses the persisted row with an independently selected running writer.
// Active captures force a deterministic stop after the mode guard, so this test can prove whether the guard accepted
// without performing a drain or CAS.
func TestRapidWriterTrialGuardBeforeQuiesce(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		before := drawWriterCASRow(rt, "before", true, true)
		selected := drawWriterCASMode(rt, "selected", false)
		target := drawWriterCASMode(rt, "target", true)
		checkWriterCASTrialGuard(rt, before, selected, target)
	})
}

// TestRecordingWriterTrialGuardExamples keeps the important row × running-mode × target combinations deterministic.
// The rapid test adds arbitrary revisions and string values; this matrix ensures absent, empty, explicit and malformed
// rows cannot be hidden by generator chance.
func TestRecordingWriterTrialGuardExamples(t *testing.T) {
	rows := map[string]writerCASRow{
		"missing":           {},
		"empty":             {found: true, revision: 7, setting: WriterSetting{Mode: ""}},
		"candidate":         {found: true, revision: 7, setting: WriterSetting{Mode: WriterCandidate}},
		"legacy":            {found: true, revision: 7, setting: WriterSetting{Mode: WriterLegacy}},
		"invalid":           {found: true, revision: 7, setting: WriterSetting{Mode: "bogus"}},
		"zero-revision-row": {found: true, revision: 0, setting: WriterSetting{Mode: ""}},
	}
	targets := []WriterMode{WriterCandidate, WriterLegacy, "", "bogus"}
	for name, row := range rows {
		for _, selected := range []WriterMode{WriterCandidate, WriterLegacy} {
			for targetIndex, target := range targets {
				t.Run(fmt.Sprintf("%s/%s/target-%d", name, selected, targetIndex), func(t *testing.T) {
					checkWriterCASTrialGuard(t, row, selected, target)
				})
			}
		}
	}
}

// writerCASStateMachine is the restart-aware reference model. Its durable state is the row; its process state is the
// selected generation plus whether a trial stopped that generation.
type writerCASStateMachine struct {
	store *writerCASStore

	rt           *RecordingRuntime
	ctl          *writerCASControl
	selected     WriterMode
	selectionErr bool
	stopped      bool
}

func newWriterCASStateMachine(t *rapid.T, initial writerCASRow) *writerCASStateMachine {
	m := &writerCASStateMachine{store: &writerCASStore{row: initial}}
	m.restart(t)
	return m
}

func (m *writerCASStateMachine) restart(t *rapid.T) {
	t.Helper()
	before := m.store.snapshot()
	setting, err := LoadWriterSetting(context.Background(), m.store)
	wantErr := !validWriterCASMode(before.effectiveMode())
	if (err != nil) != wantErr {
		t.Fatalf("restart load err=%v, wantErr=%v for row=%+v", err, wantErr, before)
	}
	if after := m.store.snapshot(); after.found != before.found || after.revision != before.revision ||
		!reflect.DeepEqual(after.setting, before.setting) {
		t.Fatalf("restart mutated the row: before=%+v after=%+v", before, after)
	}

	m.stopped = false
	if err != nil {
		m.rt = NewRecordingRuntime(true, "", nil)
		m.rt.FailSelection(err)
		m.ctl = &writerCASControl{}
		m.selected = ""
		m.selectionErr = true
		return
	}
	m.rt, m.ctl = newRunningWriterCASRuntime(setting.Mode)
	m.selected = setting.Mode
	m.selectionErr = false
}

// Check enforces the process and durable invariants after every action.
func (m *writerCASStateMachine) Check(t *rapid.T) {
	t.Helper()
	row := m.store.snapshot()
	if !row.found && row.revision != 0 {
		t.Fatalf("absent row has revision %d", row.revision)
	}
	if row.found && row.revision <= 0 {
		t.Fatalf("persisted row has nonpositive revision %d", row.revision)
	}
	if m.rt.Selected() != m.selected {
		t.Fatalf("runtime selected=%q model=%q", m.rt.Selected(), m.selected)
	}
	if m.selectionErr {
		if m.rt.SelectionError() == nil || m.rt.Ready() {
			t.Fatalf("invalid selection opened a writer: err=%v ready=%v", m.rt.SelectionError(), m.rt.Ready())
		}
		return
	}
	if m.rt.SelectionError() != nil {
		t.Fatalf("valid selection carries error: %v", m.rt.SelectionError())
	}
	if writerCASFrozen(m.rt) != m.stopped {
		t.Fatalf("frozen=%v model stopped=%v", writerCASFrozen(m.rt), m.stopped)
	}
	if m.stopped && m.rt.Ready() {
		t.Fatal("a stopped trial generation reopened for writes")
	}
	if !m.stopped && !m.rt.Ready() {
		t.Fatal("running generation is not ready before a trial")
	}
}

// Switch drives one explicit target. A differing target after a stopped generation requires Restart first; repeating
// the current or invalid target is still safe and is exercised in that state.
func (m *writerCASStateMachine) Switch(t *rapid.T) {
	t.Helper()
	target := drawWriterCASMode(t, "target", true)
	if m.stopped && validWriterCASMode(target) && target != m.selected {
		t.Skip("the stopped generation must restart before another differing trial")
	}
	active := 0
	if rapid.Bool().Draw(t, "activeCapture") {
		active = 1
	}
	concurrent := rapid.Bool().Draw(t, "concurrentCommit")
	competitor := drawWriterCASMode(t, "competitor", true)

	before := m.store.snapshot()
	reads0 := m.store.revisionReads
	compares0, successes0, conflicts0, _ := m.store.stats()
	drains0, stops0, revokes0 := m.ctl.drains, m.ctl.stops, m.ctl.revokes
	readyBefore := m.rt.Ready()

	m.ctl.active = active
	m.ctl.onDrain = nil
	if concurrent {
		m.ctl.onDrain = func() { m.store.forceWrite(competitor) }
	}
	out, err := m.rt.SwitchWriter(context.Background(), target, m.store)
	m.ctl.onDrain = nil

	if m.selectionErr {
		if !errors.Is(err, ErrRecordingWriterUnavailable) || m.store.revisionReads != reads0 {
			t.Fatalf("failed selection switch: err=%v reads delta=%d", err, m.store.revisionReads-reads0)
		}
		requireZeroWriterCASTrial(t, out)
		return
	}
	if !validWriterCASMode(target) {
		if !errors.Is(err, ErrRecordingSelectionInvalid) || m.store.revisionReads != reads0 {
			t.Fatalf("invalid target %q: err=%v reads delta=%d", target, err, m.store.revisionReads-reads0)
		}
		requireZeroWriterCASTrial(t, out)
		return
	}
	if target == m.selected {
		if !errors.Is(err, ErrRecordingSelectionInvalid) || m.store.revisionReads != reads0 {
			t.Fatalf("same target %q: err=%v reads delta=%d", target, err, m.store.revisionReads-reads0)
		}
		requireZeroWriterCASTrial(t, out)
		return
	}

	if m.store.revisionReads != reads0+1 {
		t.Fatalf("matching switch reads=%d, want one", m.store.revisionReads-reads0)
	}
	readRevision := before.revision
	if !before.found {
		readRevision = 0
	}
	if before.effectiveMode() != m.selected {
		if err == nil || m.store.compares != compares0 || m.ctl.drains != drains0 || m.ctl.stops != stops0 {
			t.Fatalf("persisted/running mismatch did not fail before quiesce: err=%v compares=%d drains=%d stops=%d",
				err, m.store.compares-compares0, m.ctl.drains-drains0, m.ctl.stops-stops0)
		}
		if m.rt.Ready() != readyBefore {
			t.Fatal("persisted/running mismatch changed readiness")
		}
		requireZeroWriterCASTrial(t, out)
		return
	}
	if active != 0 {
		if !errors.Is(err, ErrRecordingWriterFrozen) || m.store.compares != compares0 ||
			m.ctl.drains != drains0 || m.ctl.stops != stops0 {
			t.Fatalf("active capture refusal: err=%v compares=%d drains=%d stops=%d",
				err, m.store.compares-compares0, m.ctl.drains-drains0, m.ctl.stops-stops0)
		}
		if !m.rt.Ready() {
			t.Fatal("active capture refusal did not leave the writer ready")
		}
		requireZeroWriterCASTrial(t, out)
		return
	}

	// The trial has now drained, stopped and revoked the old generation even if the CAS loses.
	if m.ctl.drains != drains0+1 || m.ctl.stops != stops0+1 || m.ctl.revokes != revokes0+1 {
		t.Fatalf("completed quiesce: drains=%d stops=%d revokes=%d",
			m.ctl.drains-drains0, m.ctl.stops-stops0, m.ctl.revokes-revokes0)
	}
	compares, successes, conflicts, expected := m.store.stats()
	if compares != compares0+1 || len(expected) == 0 || expected[len(expected)-1] != readRevision {
		t.Fatalf("CAS expectations=%v, want final expected revision %d", expected, readRevision)
	}
	wantRevision := before.revision + 1
	row := m.store.snapshot()

	if concurrent {
		if err == nil || !strings.Contains(err.Error(), "writer selection changed during the trial") {
			t.Fatalf("concurrent commit err=%v, want stale-CAS conflict", err)
		}
		if successes != successes0 || conflicts != conflicts0+1 {
			t.Fatalf("CAS stats successes +%d conflicts +%d, want one conflict",
				successes-successes0, conflicts-conflicts0)
		}
		if row.revision != wantRevision || row.setting.Mode != competitor {
			t.Fatalf("stale CAS overwrote competitor: row=%+v want mode=%q revision=%d", row, competitor, wantRevision)
		}
		requireZeroWriterCASTrial(t, out)
		m.stopped = true
		return
	}

	if err != nil {
		t.Fatalf("uncontended switch failed: %v", err)
	}
	if successes != successes0+1 || conflicts != conflicts0 {
		t.Fatalf("CAS stats successes +%d conflicts +%d, want one success",
			successes-successes0, conflicts-conflicts0)
	}
	if out.Mode != target || out.Previous != m.selected || !out.RestartRequired ||
		string(out.DirectoryID) != writerCASDirectory || out.SavedRevision != wantRevision {
		t.Fatalf("trial result=%+v target=%q previous=%q revision=%d", out, target, m.selected, wantRevision)
	}
	if !row.found || row.revision != wantRevision || row.setting.Mode != target ||
		row.setting.Previous != m.selected || string(row.setting.DirectoryID) != writerCASDirectory ||
		row.setting.Receipt == nil || !row.setting.Receipt.ValidForCutover() {
		t.Fatalf("saved selection row=%+v, want target=%q previous=%q directory=%q valid receipt",
			row, target, m.selected, writerCASDirectory)
	}
	m.stopped = true
}

// Restart simulates the supervised Manager restart required after both a committed switch and a lost CAS.
func (m *writerCASStateMachine) Restart(t *rapid.T) {
	m.restart(t)
}

// ExternalWrite models another Manager committing a fresh selection independently of this trial's stale revision.
func (m *writerCASStateMachine) ExternalWrite(t *rapid.T) {
	if rapid.Bool().Draw(t, "delete") {
		m.store.forceDelete()
		return
	}
	mode := drawWriterCASMode(t, "externalMode", true)
	m.store.forceWrite(mode)
}

func TestRapidWriterSwitchStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		initial := drawWriterCASRow(rt, "initial", true, false)
		sm := newWriterCASStateMachine(rt, initial)
		rt.Repeat(rapid.StateMachineActions(sm))
	})
}

// TestRapidWriterSwitchConsecutiveRollbacks guarantees deep sequences that a random walk may miss: every case performs
// several successful alternations, repeats the committed request before and after restart, and then switches back.
func TestRapidWriterSwitchConsecutiveRollbacks(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		initial := drawWriterCASRow(rt, "initial", false, false)
		store := &writerCASStore{row: initial}
		selected := initial.effectiveMode()
		runtime, ctl := newRunningWriterCASRuntime(selected)
		cycles := 1 + rapid.IntRange(1, 5).Draw(rt, "cycles")

		for cycle := 0; cycle < cycles; cycle++ {
			target := otherWriterCASMode(selected)
			before := store.snapshot()
			compares0 := store.compares
			out, err := runtime.SwitchWriter(context.Background(), target, store)
			if err != nil {
				rt.Fatalf("cycle %d %q -> %q: %v", cycle, selected, target, err)
			}
			wantRevision := before.revision + 1
			if out.SavedRevision != wantRevision || out.Previous != selected || out.Mode != target {
				rt.Fatalf("cycle %d result=%+v want previous=%q target=%q revision=%d",
					cycle, out, selected, target, wantRevision)
			}
			if store.row.revision != wantRevision || store.row.setting.Mode != target {
				rt.Fatalf("cycle %d row=%+v, want %q revision=%d", cycle, store.row, target, wantRevision)
			}

			// Repeating the just-committed target on the stopped generation must fail the persisted/running guard and
			// must not perform a second CAS.
			reads0, comparesAfterSuccess := store.revisionReads, store.compares
			if _, err := runtime.SwitchWriter(context.Background(), target, store); err == nil {
				rt.Fatalf("cycle %d repeated committed target unexpectedly succeeded", cycle)
			}
			if store.compares != comparesAfterSuccess || store.revisionReads != reads0+1 {
				rt.Fatalf("cycle %d stale repeat performed another CAS or skipped its read", cycle)
			}

			var restarted *RecordingRuntime
			restarted, ctl, err = restartWriterCASRuntime(store)
			if err != nil {
				rt.Fatalf("cycle %d restart: %v", cycle, err)
			}
			runtime = restarted
			if runtime.Selected() != target {
				rt.Fatalf("cycle %d restart selected=%q want %q", cycle, runtime.Selected(), target)
			}

			// The same explicit choice is rejected as already selected, without reading or writing the row.
			reads0 = store.revisionReads
			compares0 = store.compares
			if _, err := runtime.SwitchWriter(context.Background(), target, store); !errors.Is(err, ErrRecordingSelectionInvalid) {
				rt.Fatalf("cycle %d same-target restart repeat err=%v", cycle, err)
			}
			if store.revisionReads != reads0 || store.compares != compares0 {
				rt.Fatalf("cycle %d same-target repeat touched the store", cycle)
			}
			if ctl.stops != 0 {
				rt.Fatalf("cycle %d same-target repeat stopped the new writer", cycle)
			}
			selected = target
		}
	})
}

type writerCASOutcome struct {
	out TrialResult
	err error
}

// TestRapidWriterConcurrentTrialsShareOneRevision drives two real runtimes through the same read/drain/CAS window.
// The barrier makes both trials read the same row revision before either reaches CompareSettingRevision; exactly one
// CAS may commit, and the loser must keep its generation frozen rather than report success.
func TestRapidWriterConcurrentTrialsShareOneRevision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		initial := drawWriterCASRow(rt, "initial", false, false)
		store := &writerCASStore{row: initial}
		selected := initial.effectiveMode()
		target := otherWriterCASMode(selected)
		before := store.snapshot()

		barrier := &writerCASDrainBarrier{arrived: make(chan struct{}, 2), release: make(chan struct{})}
		runtimeA, ctlA := newRunningWriterCASRuntime(selected)
		runtimeB, ctlB := newRunningWriterCASRuntime(selected)
		ctlA.barrier, ctlB.barrier = barrier, barrier
		outcomes := make(chan writerCASOutcome, 2)
		run := func(runtime *RecordingRuntime) {
			out, err := runtime.SwitchWriter(context.Background(), target, store)
			outcomes <- writerCASOutcome{out: out, err: err}
		}

		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(barrier.release) }) }
		defer release()

		go run(runtimeA)
		go run(runtimeB)
		for arrived := 0; arrived < 2; arrived++ {
			select {
			case <-barrier.arrived:
			case outcome := <-outcomes:
				rt.Fatalf("trial returned before both drains synchronized: out=%+v err=%v", outcome.out, outcome.err)
			case <-time.After(10 * time.Second):
				rt.Fatal("timed out waiting for both trials to reach the CAS window")
			}
		}
		release()

		var winner TrialResult
		successes, conflicts := 0, 0
		for i := 0; i < 2; i++ {
			select {
			case outcome := <-outcomes:
				switch {
				case outcome.err == nil:
					successes++
					winner = outcome.out
				case strings.Contains(outcome.err.Error(), "writer selection changed during the trial"):
					conflicts++
					requireZeroWriterCASTrial(rt, outcome.out)
				default:
					rt.Fatalf("unexpected concurrent trial error: %v", outcome.err)
				}
			case <-time.After(10 * time.Second):
				rt.Fatal("timed out waiting for concurrent trials")
			}
		}
		if successes != 1 || conflicts != 1 {
			rt.Fatalf("concurrent trials successes=%d conflicts=%d, want 1/1", successes, conflicts)
		}

		compares, casSuccesses, casConflicts, expected := store.stats()
		readRevision := before.revision
		if !before.found {
			readRevision = 0
		}
		if compares != 2 || casSuccesses != 1 || casConflicts != 1 || len(expected) != 2 ||
			expected[0] != readRevision || expected[1] != readRevision {
			rt.Fatalf("CAS stats compares=%d successes=%d conflicts=%d expected=%v readRevision=%d",
				compares, casSuccesses, casConflicts, expected, readRevision)
		}
		row := store.snapshot()
		wantRevision := before.revision + 1
		if row.revision != wantRevision || row.setting.Mode != target || winner.SavedRevision != wantRevision {
			rt.Fatalf("committed row=%+v winner revision=%d, want mode=%q revision=%d",
				row, winner.SavedRevision, target, wantRevision)
		}
		if ctlA.stops != 1 || ctlB.stops != 1 || !writerCASFrozen(runtimeA) || !writerCASFrozen(runtimeB) ||
			runtimeA.Ready() || runtimeB.Ready() {
			rt.Fatalf("both generations must be stopped and frozen: stops A=%d B=%d ready A=%v B=%v",
				ctlA.stops, ctlB.stops, runtimeA.Ready(), runtimeB.Ready())
		}
	})
}
