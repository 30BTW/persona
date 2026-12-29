package supervisequeue

import (
	"encoding/json"
	"maps"
	"testing"
	"time"
)

func scopedSelf(g TurnScoped) TurnScoped { return g }

func TestToldMark(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	before := now.Add(-time.Hour)
	for _, tc := range []struct {
		name                              string
		told                              *time.Time
		wasTakenBack, takenBack, accepted bool
		wantOK, wantNow                   bool
	}{
		{name: "untold is told now", wantOK: true, wantNow: true},
		{name: "untold is taken back now", takenBack: true, wantOK: true, wantNow: true},
		{name: "told stays told", told: &before},
		{name: "told is not taken back by a drop", told: &before, takenBack: true},
		{name: "told is taken back when its queued copy left", told: &before, takenBack: true, accepted: true, wantOK: true},
		{name: "taken back is told now", told: &before, wasTakenBack: true, wantOK: true, wantNow: true},
		{name: "taken back stays taken back", told: &before, wasTakenBack: true, takenBack: true},
		{name: "taken back stays so when withdrawn again", told: &before, wasTakenBack: true, takenBack: true, accepted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, ok := ToldMark(tc.told, tc.wasTakenBack, tc.takenBack, tc.accepted, now)
			if ok != tc.wantOK {
				t.Fatalf("marked = %v, want %v", ok, tc.wantOK)
			}
			switch {
			case !ok && next != tc.told:
				t.Fatal("an unchanged mark came back with another time")
			case ok && tc.wantNow && (next == nil || !next.Equal(now)):
				t.Fatalf("told = %v, want now", next)
			case ok && !tc.wantNow && (next == nil || !next.Equal(before)):
				t.Fatalf("told = %v, want the time it was told at", next)
			}
		})
	}
}

func TestRetractedStop(t *testing.T) {
	for _, tc := range []struct {
		fromDirective, waits, ledgerTakenBack bool
		wantTold, wantBack                    bool
	}{
		{wantTold: true},
		{waits: true, wantBack: true},
		{ledgerTakenBack: true},
		{waits: true, ledgerTakenBack: true, wantBack: true},
		{fromDirective: true, wantTold: true},
		{fromDirective: true, waits: true, wantTold: true},
		{fromDirective: true, ledgerTakenBack: true, wantTold: true},
		{fromDirective: true, waits: true, ledgerTakenBack: true, wantTold: true},
	} {
		told, back := RetractedStop(tc.fromDirective, tc.waits, tc.ledgerTakenBack)
		if told != tc.wantTold || back != tc.wantBack {
			t.Errorf("RetractedStop(%v, %v, %v) = told %v, back %v; want %v, %v", tc.fromDirective, tc.waits, tc.ledgerTakenBack, told, back, tc.wantTold, tc.wantBack)
		}
	}
}

func TestForgetWithdrawnStops(t *testing.T) {
	slot := func(parts ...string) string {
		raw, _ := json.Marshal(parts)
		return string(raw)
	}
	type seen struct{ stretch string }
	stop := WithdrawnStop{todo: "todo_1", machine: "box", session: "s1", kind: "idle", report: "", to: "", key: "stretch-2"}
	own := slot("todo_1", "box", "", "s1", "", "idle", "")
	history := map[string]seen{
		own: {stretch: "stretch-2"},
		slot("todo_1", "box", "", "s1", "", "idle", "", "leader"): {stretch: "stretch-2"}, // another recipient's
		slot("todo_1", "box", "", "s2", "", "idle", ""):           {stretch: "stretch-2"}, // another agent's
		slot("todo_2", "box", "", "s1", "", "idle", ""):           {stretch: "stretch-2"}, // another task's
		slot("todo_1", "box", "", "s1", "", "report", ""):         {stretch: "stretch-2"}, // another kind's
		"rewound|todo_1":      {}, // not a slot at all
		slot("todo_1", "box"): {}, // too short for one
	}
	want := maps.Clone(history)
	delete(want, own)
	got := ForgetWithdrawnStops(history, []WithdrawnStop{stop}, func(f seen) string { return f.stretch })
	if !maps.Equal(got, want) {
		t.Fatalf("forgot %v, want only the stop's own slot gone: %v", got, want)
	}
	if len(history) != len(want)+1 {
		t.Fatal("the history that was passed in was changed")
	}
	// A slot another stretch reserved is not this stop's; one from before stretches were kept is anybody's.
	other := map[string]seen{own: {stretch: "stretch-1"}}
	if got := ForgetWithdrawnStops(other, []WithdrawnStop{stop}, func(f seen) string { return f.stretch }); len(got) != 1 {
		t.Fatal("a slot reserved by another stretch was released")
	}
	old := map[string]seen{own: {}}
	if got := ForgetWithdrawnStops(old, []WithdrawnStop{stop}, func(f seen) string { return f.stretch }); len(got) != 0 {
		t.Fatal("a slot kept without its stretch was not released")
	}
	to := stop
	to.to = "leader"
	if got := ForgetWithdrawnStops(history, []WithdrawnStop{to}, func(f seen) string { return f.stretch }); len(got) != len(history)-1 || len(got) == 0 {
		t.Fatalf("a stop told to a recipient released %d slots, want its own only", len(history)-len(got))
	} else if _, kept := got[own]; !kept {
		t.Fatal("a stop told to a recipient released the slot of the one told to nobody in particular")
	}
}

func TestRecordTurnHandled(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	now := t0.Add(time.Minute)
	report := TurnScoped{todo: "todo_1", key: "report-1", report: true, turnAt: t0, at: t0}
	idle := TurnScoped{todo: "todo_1", key: "idle-1", idle: true, turnAt: t0, at: t0.Add(time.Second)}

	var handled map[string]TurnHandledMark
	if prev, had, changed := RecordTurnHandled(&handled, []TurnScoped{{todo: "todo_1", key: "other"}, {key: "no task", report: true}}, scopedSelf, now); changed || prev != nil || had != nil || handled != nil {
		t.Fatal("signals that are not turn-scoped left a mark")
	}
	prev, had, changed := RecordTurnHandled(&handled, []TurnScoped{report, idle}, scopedSelf, now)
	want := TurnHandledMark{reportKey: "report-1", reportAt: t0, idleKey: "idle-1", idleAt: t0, handledAt: now}
	if !changed || handled["todo_1"] != want || had["todo_1"] || prev["todo_1"] != (TurnHandledMark{}) {
		t.Fatalf("a report and a stop in one batch = %+v (changed %v, had %v), want %+v", handled["todo_1"], changed, had, want)
	}
	if _, _, again := RecordTurnHandled(&handled, []TurnScoped{report, idle}, scopedSelf, now); again {
		t.Fatal("the same batch at the same time changed the mark again")
	}

	// A later turn's report alone retires the stop that was handled before it; a later stop alone, the report.
	later := now.Add(time.Hour)
	next := TurnScoped{todo: "todo_1", key: "report-2", report: true, turnAt: later, at: later}
	prev, had, changed = RecordTurnHandled(&handled, []TurnScoped{next}, scopedSelf, later)
	if got := handled["todo_1"]; !changed || got.idleKey != "" || !got.idleAt.IsZero() || got.reportKey != "report-2" || !had["todo_1"] || prev["todo_1"] != want {
		t.Fatalf("a later report left %+v (had %v, before %+v)", got, had, prev)
	}
	RestoreTurnHandled(handled, prev, had)
	if handled["todo_1"] != want {
		t.Fatalf("restored %+v, want %+v", handled["todo_1"], want)
	}
	stopLater := TurnScoped{todo: "todo_1", key: "idle-2", idle: true, turnAt: later, at: later}
	RecordTurnHandled(&handled, []TurnScoped{stopLater}, scopedSelf, later)
	if got := handled["todo_1"]; got.reportKey != "" || !got.reportAt.IsZero() || got.idleKey != "idle-2" || !got.handledAt.Equal(later) {
		t.Fatalf("a later stop left %+v", got)
	}

	// A task with no mark before gets none back.
	fresh := map[string]TurnHandledMark{}
	prev, had, _ = RecordTurnHandled(&fresh, []TurnScoped{{todo: "todo_2", key: "idle", idle: true}}, scopedSelf, now)
	if got := fresh["todo_2"]; got.idleKey != "idle" || !got.idleAt.IsZero() || !got.handledAt.Equal(now) {
		t.Fatalf("a stop with no times left %+v", got)
	}
	RestoreTurnHandled(fresh, prev, had)
	if len(fresh) != 0 {
		t.Fatalf("restoring a task that had no mark left %+v", fresh)
	}
}

func TestForgetTurnHandled(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	mark := TurnHandledMark{reportKey: "report-1", reportAt: t0, idleKey: "idle-1", idleAt: t0, handledAt: t0}
	handled := map[string]TurnHandledMark{"todo_1": mark}
	if ForgetTurnHandled(handled, []TurnScoped{{todo: "todo_1", key: "report-0", report: true}, {todo: "todo_2", key: "idle-1", idle: true}, {key: "idle-1", idle: true}}, scopedSelf) || handled["todo_1"] != mark {
		t.Fatal("another key, another task or no task forgot a mark")
	}
	if !ForgetTurnHandled(handled, []TurnScoped{{todo: "todo_1", key: "report-1", report: true}}, scopedSelf) || handled["todo_1"].reportKey != "" || handled["todo_1"].idleKey != "idle-1" {
		t.Fatalf("forgetting the report left %+v", handled["todo_1"])
	}
	if !ForgetTurnHandled(handled, []TurnScoped{{todo: "todo_1", key: "idle-1", idle: true}}, scopedSelf) || len(handled) != 0 {
		t.Fatalf("a mark that keeps neither stayed: %+v", handled)
	}
}

func TestTurnHandledMarkSuppresses(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	mark := TurnHandledMark{reportKey: "report-1", reportAt: t0, idleKey: "idle-1", idleAt: t0, handledAt: t0.Add(time.Minute)}
	for _, tc := range []struct {
		name string
		g    TurnScoped
		want bool
	}{
		{name: "a stop of the reported turn", g: TurnScoped{key: "idle-9", idle: true, turnAt: t0}, want: true},
		{name: "the handled stop itself", g: TurnScoped{key: "idle-1", idle: true, turnAt: t0}},
		{name: "a stop of a later turn", g: TurnScoped{key: "idle-9", idle: true, turnAt: t0.Add(time.Second)}},
		{name: "a report of the handled stop's turn", g: TurnScoped{key: "report-9", report: true, turnAt: t0.Add(time.Minute)}, want: true},
		{name: "the handled report itself", g: TurnScoped{key: "report-1", report: true, turnAt: t0}},
		{name: "a report after it was handled", g: TurnScoped{key: "report-9", report: true, turnAt: t0.Add(time.Hour)}},
		{name: "a signal with no turn time", g: TurnScoped{key: "idle-9", idle: true}},
		{name: "a signal that is neither", g: TurnScoped{key: "x", turnAt: t0}},
	} {
		if got := mark.Suppresses(tc.g); got != tc.want {
			t.Errorf("%s: suppressed = %v, want %v", tc.name, got, tc.want)
		}
	}
	if (TurnHandledMark{idleKey: "idle-1", handledAt: t0}).Suppresses(TurnScoped{key: "idle-9", idle: true, turnAt: t0}) {
		t.Error("a stop was suppressed with no report handled")
	}
}

func TestSignalTurnTime(t *testing.T) {
	at := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	keyed := at.Add(-time.Hour)
	stamp := keyed.Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name         string
		report, idle bool
		key          string
		latest       time.Time
		want         time.Time
	}{
		{name: "a report with neither says its own time", report: true, key: "report-1", want: at},
		{name: "a report's latest report", report: true, key: "report-1", latest: keyed, want: keyed},
		{name: "a read-only stop's key", report: true, key: ReadonlyStopKey + stamp, want: keyed},
		{name: "the later of the two", report: true, key: ReadonlyStopKey + stamp, latest: at.Add(time.Minute), want: at.Add(time.Minute)},
		{name: "a follow-up stop's key", idle: true, key: "supervisor-follow-up:" + stamp, want: keyed},
		{name: "a stop's own time", idle: true, key: "idle-1", latest: keyed, want: at},
		{name: "another kind's own time", key: ReadonlyStopKey + stamp, latest: keyed, want: at},
	} {
		if got := SignalTurnTime(tc.report, tc.idle, tc.key, tc.latest, at); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	for key, want := range map[string]bool{"report-1": true, "": true, "missing-delivery-pr:x": false, "promise:x": false, "wait-until-dialog@x": false, "agent-wait-linked@x": false, "closeout-wait@x": false} {
		if got := TurnScopedReportKey(key); got != want {
			t.Errorf("TurnScopedReportKey(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestTurnScopedSiblingAndBatchMark(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	stop := TurnScoped{todo: "todo_1", key: "idle-1", idle: true, turnAt: t0, at: t0.Add(time.Second)}
	for _, tc := range []struct {
		name     string
		g        TurnScoped
		prevKind string
		prevAt   time.Time
		want     bool
	}{
		{name: "the other kind, no later", g: stop, prevKind: "report", prevAt: t0, want: true},
		{name: "the same kind", g: stop, prevKind: "idle", prevAt: t0},
		{name: "nothing accepted before", g: stop, prevAt: t0},
		{name: "a later turn", g: stop, prevKind: "report", prevAt: t0.Add(-time.Second)},
		{name: "no turn time", g: TurnScoped{todo: "todo_1", idle: true}, prevKind: "report", prevAt: t0},
		{name: "not turn-scoped", g: TurnScoped{todo: "todo_1", turnAt: t0}, prevKind: "report", prevAt: t0},
		{name: "no task", g: TurnScoped{idle: true, turnAt: t0}, prevKind: "report", prevAt: t0},
	} {
		if got := tc.g.SiblingSaid("idle", tc.prevKind, tc.prevAt); got != tc.want {
			t.Errorf("%s: sibling said = %v, want %v", tc.name, got, tc.want)
		}
	}

	now := t0.Add(time.Hour)
	if kind, at := stop.BatchMark("idle", now, "", time.Time{}, false); kind != "idle" || !at.Equal(t0.Add(time.Second)) {
		t.Errorf("a stop alone = %s at %v, want idle at its own later time", kind, at)
	}
	report := TurnScoped{todo: "todo_1", key: "report-1", report: true, turnAt: t0, at: t0.Add(time.Second)}
	if kind, at := report.BatchMark("report", now, "", time.Time{}, false); kind != "report" || !at.Equal(t0) {
		t.Errorf("a report alone = %s at %v, want report at its turn time", kind, at)
	}
	if kind, at := (TurnScoped{todo: "todo_1", report: true}).BatchMark("report", now, "", time.Time{}, false); kind != "report" || !at.Equal(now) {
		t.Errorf("a report with no time = %s at %v, want report now", kind, at)
	}
	if kind, at := report.BatchMark("report", now, "idle", t0.Add(time.Minute), true); kind != "both" || !at.Equal(t0.Add(time.Minute)) {
		t.Errorf("after a stop in the batch = %s at %v, want both at the later time", kind, at)
	}
	if kind, at := report.BatchMark("report", now, "report", t0.Add(-time.Minute), true); kind != "report" || !at.Equal(t0) {
		t.Errorf("after a report in the batch = %s at %v, want report at the later time", kind, at)
	}
	if kind, _ := report.BatchMark("report", now, "idle", t0, false); kind != "report" {
		t.Errorf("a signal of another batch made it %s", kind)
	}
}

// TestTurnHandledMarkStoredShape: the ledger's stored document spells a mark as it did when the mark was the root
// package's own record with these field tags, leaves out what a mark does not keep, and reads it back.
func TestTurnHandledMarkStoredShape(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mark := TurnHandledMark{reportKey: "report-1", reportAt: t0, idleKey: "idle-1", idleAt: t0.Add(time.Second), handledAt: t0.Add(time.Minute)}
	raw, err := json.Marshal(map[string]TurnHandledMark{"todo_1": mark, "todo_2": {idleKey: "idle-2"}, "todo_3": {}})
	const want = `{"todo_1":{"report_key":"report-1","report_at":"2026-12-01T10:00:00Z","idle_key":"idle-1","idle_at":"2026-12-01T10:00:01Z","handled_at":"2026-12-01T10:01:00Z"},"todo_2":{"idle_key":"idle-2"},"todo_3":{}}`
	if err != nil || string(raw) != want {
		t.Fatalf("stored = %s (%v), want %s", raw, err, want)
	}
	var back map[string]TurnHandledMark
	if err := json.Unmarshal(raw, &back); err != nil || back["todo_1"] != mark || back["todo_2"] != (TurnHandledMark{idleKey: "idle-2"}) || back["todo_3"] != (TurnHandledMark{}) {
		t.Fatalf("read back %+v (%v), want what was stored", back, err)
	}
	if err := json.Unmarshal([]byte(`{"todo_1":{"report_at":7}}`), &back); err == nil {
		t.Fatal("a mark that is not one was read without an error")
	}
}
