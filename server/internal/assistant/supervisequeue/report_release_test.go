package supervisequeue

import (
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type testPendingReport struct {
	todo      string
	isReport  bool
	machine   string
	session   string
	notBefore time.Time
}

func TestShouldReleaseHeldReport(t *testing.T) {
	multi := NewReportReleaseScope(true, 2, "", "")
	single := NewReportReleaseScope(true, 1, "m1", "s1")
	singleNoSole := NewReportReleaseScope(true, 1, "", "")
	legacy := NewReportReleaseScope(true, 0, "", "")
	unknown := NewReportReleaseScope(false, 0, "", "")

	cases := []struct {
		name                           string
		scope                          ReportReleaseScope
		stopM, stopS, reportM, reportS string
		want                           bool
	}{
		{"multi exact match", multi, "m1", "s1", "m1", "s1", true},
		{"multi same machine different session", multi, "m1", "s1", "m1", "s2", false},
		{"multi different machine same session", multi, "m1", "s1", "m2", "s1", false},
		{"multi different machine and session", multi, "m1", "s1", "m2", "s2", false},
		{"multi unattributed stop", multi, "", "", "m1", "s2", false},
		{"multi stop machine only", multi, "m1", "", "m1", "s2", false},
		{"multi stop session only", multi, "", "s2", "m1", "s2", false},
		{"multi unattributed report", multi, "m1", "s1", "", "", false},
		{"multi report machine only", multi, "m1", "s1", "m1", "", false},
		{"multi report session only", multi, "m1", "s1", "", "s1", false},
		{"multi both unattributed", multi, "", "", "", "", false},
		{"single exact match", single, "m1", "s1", "m1", "s1", true},
		{"single explicit mismatch", single, "m1", "s1", "m1", "s2", false},
		{"single unattributed stop matches sole report", single, "", "", "m1", "s1", true},
		{"single unattributed stop rejects foreign report", single, "", "", "m1", "s2", false},
		{"single unattributed report matches sole stop", single, "m1", "s1", "", "", true},
		{"single unattributed report rejects foreign stop", single, "m2", "s1", "", "", false},
		{"single partial stop rejected", single, "m1", "", "m1", "s1", false},
		{"single partial report rejected", single, "m1", "s1", "m1", "", false},
		{"single both unattributed", single, "", "", "", "", true},
		{"single missing sole fails closed on attributed", singleNoSole, "", "", "m1", "s1", false},
		{"legacy unlinked both unattributed", legacy, "", "", "", "", true},
		{"legacy unlinked attributed report rejects unattributed stop", legacy, "", "", "m1", "s1", false},
		{"legacy unlinked attributed stop rejects unattributed report", legacy, "m1", "s1", "", "", false},
		{"legacy unlinked exact attributed match", legacy, "m1", "s1", "m1", "s1", true},
		{"unknown lookup exact match still releases", unknown, "m1", "s1", "m1", "s1", true},
		{"unknown lookup mismatch refused", unknown, "m1", "s1", "m2", "s1", false},
		{"unknown lookup unattributed fails closed", unknown, "", "", "", "", false},
		{"unknown lookup unattributed stop fails closed", unknown, "", "", "m1", "s1", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.scope.ShouldReleaseHeldReport(tc.stopM, tc.stopS, tc.reportM, tc.reportS); got != tc.want {
				t.Fatalf("ShouldReleaseHeldReport(%q,%q,%q,%q) = %v, want %v", tc.stopM, tc.stopS, tc.reportM, tc.reportS, got, tc.want)
			}
		})
	}
}

func TestReleaseHeldReportsSelectiveAndNonTurnNoOp(t *testing.T) {
	holdUntil := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
	makePending := func() map[string]testPendingReport {
		return map[string]testPendingReport{
			"todo_1|report:question": {todo: "todo_1", isReport: true, machine: "m1", session: "a", notBefore: holdUntil},
			"todo_1|report:blocked":  {todo: "todo_1", isReport: true, machine: "m1", session: "b", notBefore: holdUntil},
			"todo_1|report:done":     {todo: "todo_1", isReport: true, machine: "m2", session: "a", notBefore: holdUntil},
			"todo_2|report:question": {todo: "todo_2", isReport: true, machine: "m1", session: "a", notBefore: holdUntil},
			"todo_1|idle":            {todo: "todo_1", isReport: false, machine: "m1", session: "a", notBefore: holdUntil},
			"todo_1|report:ready":    {todo: "todo_1", isReport: true, machine: "m1", session: "a"},
		}
	}
	inspect := func(r testPendingReport) (bool, string, string, string, time.Time) {
		return r.isReport, r.todo, r.machine, r.session, r.notBefore
	}
	clear := func(r testPendingReport) testPendingReport {
		r.notBefore = time.Time{}
		return r
	}
	scope := NewReportReleaseScope(true, 2, "", "")

	// Non-turn signals (e.g. handoff or unrelated signal) must never release any held report.
	p0 := makePending()
	if ids := ReleaseHeldReports(p0, "todo_1", false, scope, "m1", "a", inspect, clear); len(ids) != 0 {
		t.Fatalf("non-turn signal released %v", ids)
	}
	if p0["todo_1|report:question"].notBefore.IsZero() {
		t.Fatal("non-turn signal cleared report hold")
	}

	// Agent (m1, a) stops: only its held report on todo_1 is released.
	p1 := makePending()
	ids := ReleaseHeldReports(p1, "todo_1", true, scope, "m1", "a", inspect, clear)
	if !slices.Equal(ids, []string{"todo_1|report:question"}) {
		t.Fatalf("released ids = %v, want [todo_1|report:question]", ids)
	}
	if !p1["todo_1|report:question"].notBefore.IsZero() {
		t.Fatal("matching agent's report was not released")
	}
	for _, kept := range []string{"todo_1|report:blocked", "todo_1|report:done", "todo_2|report:question", "todo_1|idle"} {
		if !p1[kept].notBefore.Equal(holdUntil) {
			t.Fatalf("%s hold mutated: got %v want %v", kept, p1[kept].notBefore, holdUntil)
		}
	}

	// Unattributed stop on multi-agent task releases nothing.
	p2 := makePending()
	if ids := ReleaseHeldReports(p2, "todo_1", true, scope, "", "", inspect, clear); len(ids) != 0 {
		t.Fatalf("unattributed stop released %v on multi-agent task", ids)
	}
	for _, kept := range []string{"todo_1|report:question", "todo_1|report:blocked", "todo_1|report:done"} {
		if !p2[kept].notBefore.Equal(holdUntil) {
			t.Fatalf("unattributed stop cleared %s", kept)
		}
	}
}

func TestReportReleaseScopeProperties(t *testing.T) {
	machines := []string{"", "m1", "m2", "m3"}
	sessions := []string{"", "s1", "s2", "s3"}
	todos := []string{"todo_a", "todo_b"}

	rapid.Check(t, func(rt *rapid.T) {
		todoKnown := rapid.Bool().Draw(rt, "todoKnown")
		agents := rapid.IntRange(0, 4).Draw(rt, "agents")
		soleM := rapid.SampledFrom(machines).Draw(rt, "soleM")
		soleS := rapid.SampledFrom(sessions).Draw(rt, "soleS")
		scope := NewReportReleaseScope(todoKnown, agents, soleM, soleS)

		turnEnd := rapid.Bool().Draw(rt, "turnEnd")
		stopTodo := rapid.SampledFrom([]string{"", "todo_a", "todo_b"}).Draw(rt, "stopTodo")
		stopM := rapid.SampledFrom(machines).Draw(rt, "stopM")
		stopS := rapid.SampledFrom(sessions).Draw(rt, "stopS")

		holdUntil := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
		count := rapid.IntRange(0, 8).Draw(rt, "pendingCount")
		pending := make(map[string]testPendingReport, count)
		before := make(map[string]testPendingReport, count)
		for i := range count {
			id := "sig_" + string(rune('a'+i))
			held := rapid.Bool().Draw(rt, "held_"+id)
			var nb time.Time
			if held {
				nb = holdUntil.Add(time.Duration(i+1) * time.Second)
			}
			item := testPendingReport{
				todo:      rapid.SampledFrom(todos).Draw(rt, "todo_"+id),
				isReport:  rapid.Bool().Draw(rt, "isReport_"+id),
				machine:   rapid.SampledFrom(machines).Draw(rt, "m_"+id),
				session:   rapid.SampledFrom(sessions).Draw(rt, "s_"+id),
				notBefore: nb,
			}
			pending[id] = item
			before[id] = item
		}

		inspect := func(r testPendingReport) (bool, string, string, string, time.Time) {
			return r.isReport, r.todo, r.machine, r.session, r.notBefore
		}
		clear := func(r testPendingReport) testPendingReport {
			r.notBefore = time.Time{}
			return r
		}

		released := ReleaseHeldReports(pending, stopTodo, turnEnd, scope, stopM, stopS, inspect, clear)
		releasedSet := make(map[string]bool, len(released))
		for _, id := range released {
			if releasedSet[id] {
				rt.Fatalf("duplicate released id %q", id)
			}
			releasedSet[id] = true
		}

		stopComplete := stopM != "" && stopS != ""
		for id, orig := range before {
			cur := pending[id]
			wasReleased := releasedSet[id]
			if wasReleased != (!orig.notBefore.IsZero() && cur.notBefore.IsZero()) {
				rt.Fatalf("released set disagrees with state mutation for %s: released=%v before=%v after=%v", id, wasReleased, orig.notBefore, cur.notBefore)
			}
			if !wasReleased && !cur.notBefore.Equal(orig.notBefore) {
				rt.Fatalf("unreleased entry %s changed NotBefore: before=%v after=%v", id, orig.notBefore, cur.notBefore)
			}
			if !wasReleased {
				continue
			}

			// Invariant 1: only held reports of the same non-empty task on a real turn-end signal may be released.
			if !turnEnd || stopTodo == "" || !orig.isReport || orig.todo != stopTodo || orig.notBefore.IsZero() {
				rt.Fatalf("invalid release of %s (turnEnd=%v stopTodo=%q orig=%+v)", id, turnEnd, stopTodo, orig)
			}

			// Invariant 2: when both sources are complete, machine and session must match exactly.
			repComplete := orig.machine != "" && orig.session != ""
			if stopComplete && repComplete && (stopM != orig.machine || stopS != orig.session) {
				rt.Fatalf("cross-agent release: stop=(%q,%q) released report=(%q,%q)", stopM, stopS, orig.machine, orig.session)
			}

			// Invariant 3: partial attribution (missing only machine or only session) never releases.
			stopPartial := (stopM != "") != (stopS != "")
			repPartial := (orig.machine != "") != (orig.session != "")
			if stopPartial || repPartial {
				rt.Fatalf("partial attribution released: stop=(%q,%q) report=(%q,%q)", stopM, stopS, orig.machine, orig.session)
			}

			// Invariant 4: in multi-agent tasks or unknown task lookups, both sides must be complete and identical.
			if !todoKnown || agents > 1 {
				if !stopComplete || !repComplete || stopM != orig.machine || stopS != orig.session {
					rt.Fatalf("multi-agent/unknown scope released non-exact pair: todoKnown=%v agents=%d stop=(%q,%q) report=(%q,%q)",
						todoKnown, agents, stopM, stopS, orig.machine, orig.session)
				}
			}

			// Invariant 5: single-agent one-sided attribution must match the sole agent; legacy 0-agent never mixes attributed/unattributed.
			if stopComplete != repComplete {
				if !todoKnown || agents != 1 || soleM == "" || soleS == "" {
					rt.Fatalf("one-sided attribution released outside verified sole-agent scope: scope=%+v stop=(%q,%q) report=(%q,%q)",
						scope, stopM, stopS, orig.machine, orig.session)
				}
				if stopComplete && (stopM != soleM || stopS != soleS) {
					rt.Fatalf("stop (%q,%q) != sole (%q,%q) released unattributed report", stopM, stopS, soleM, soleS)
				}
				if repComplete && (orig.machine != soleM || orig.session != soleS) {
					rt.Fatalf("unattributed stop released foreign report (%q,%q) != sole (%q,%q)", orig.machine, orig.session, soleM, soleS)
				}
			}
		}

		// Invariant 6: idempotence — re-running ReleaseHeldReports releases nothing further.
		if again := ReleaseHeldReports(pending, stopTodo, turnEnd, scope, stopM, stopS, inspect, clear); len(again) != 0 {
			rt.Fatalf("second pass released additional reports: %v", again)
		}
	})
}
