package supervisequeue

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"pgregory.net/rapid"
)

func TestQueuedNoticeKeepsOnlyItsOwnAdmittedSibling(t *testing.T) {
	at := time.Unix(2, 0)
	a, b := NewTurnAgent("1", "a"), NewTurnAgent("1", "b")
	stop := NewTurnScoped("task", "stop", false, true, at.Add(-time.Second), at).Of(a)
	report := NewTurnScoped("task", "report", true, false, at, at).Of(a)
	mark := TurnHandledMark{reportKey: "report", reportAt: at, agent: a}
	scope := func(g TurnScoped) TurnScoped { return g }
	batch := WithQueuedNoticeBatch(t.Context(), []TurnScoped{stop, report})
	if NoticeSuppressed(batch, stop, mark, true, scope) {
		t.Fatal("an admitted sibling does not make the stop a late signal")
	}
	wrongAgent := WithQueuedNoticeBatch(t.Context(), []TurnScoped{stop, report.Of(b)})
	if !NoticeSuppressed(wrongAgent, stop, mark, true, scope) || !NoticeSuppressed(batch, stop, mark, false, scope) ||
		!NoticeSuppressed(batch, stop.Under(at, TurnDirectives{}), mark, true, scope) {
		t.Fatal("a different delivery or a real directive must still suppress the stop")
	}
}

func TestJoinTurnReportsKeepsDistinctSources(t *testing.T) {
	a := prompts.SuperviseEntry{ID: "task", Kind: "idle", TurnMachine: "1", TurnWork: time.Unix(1, 0), Session: "shared", AgentID: "shared-first"}
	b := a
	b.AgentID = "shared-second"
	question := a
	question.Kind, question.Report, question.Said = "report", "question", "question text"
	blocked := b
	blocked.Kind, blocked.Report, blocked.Said = "report", "blocked", "blocked text"

	for _, order := range [][]prompts.SuperviseEntry{{a, b, question, blocked}, {blocked, question, b, a}} {
		got := JoinTurnReports(order)
		if len(got) != 2 {
			t.Errorf("want each stop joined with its own report: %+v", got)
			continue
		}
		want := map[string]string{a.AgentID: question.Said, b.AgentID: blocked.Said}
		for _, e := range got {
			if e.Kind != "idle" || e.Said != want[e.AgentID] {
				t.Errorf("stop and report do not match: %+v", e)
			}
		}
	}
}

func TestJoinTurnReportsLeavesUnprovenMatchesSeparate(t *testing.T) {
	stop := prompts.SuperviseEntry{ID: "task", Kind: "idle", Round: 2, TurnMachine: "1", TurnWork: time.Unix(1, 0), Session: "shared", AgentID: "shared-first"}
	report := stop
	report.Kind, report.Report, report.Said = "report", "question", "choose a direction"
	for _, tc := range []struct {
		name   string
		change func(*prompts.SuperviseEntry)
	}{
		{"missing machine", func(e *prompts.SuperviseEntry) { e.TurnMachine = "" }},
		{"missing session", func(e *prompts.SuperviseEntry) { e.AgentID, e.Session = "", "" }},
		{"short session only", func(e *prompts.SuperviseEntry) { e.AgentID = "" }},
		{"different machine", func(e *prompts.SuperviseEntry) { e.TurnMachine = "2" }},
		{"short session collision", func(e *prompts.SuperviseEntry) { e.AgentID = "shared-second" }},
		{"missing work key", func(e *prompts.SuperviseEntry) { e.TurnWork = time.Time{} }},
		{"different work in the same round", func(e *prompts.SuperviseEntry) { e.TurnWork = e.TurnWork.Add(time.Second) }},
		{"different round", func(e *prompts.SuperviseEntry) { e.Round++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := report
			tc.change(&other)
			list := []prompts.SuperviseEntry{other, stop}
			if got := JoinTurnReports(list); !reflect.DeepEqual(got, list) {
				t.Errorf("want both entries unchanged, got %+v", got)
			}
		})
	}
	list := []prompts.SuperviseEntry{stop, report, stop}
	if got := JoinTurnReports(list); !reflect.DeepEqual(got, list) {
		t.Errorf("two possible stops must not claim the report, got %+v", got)
	}
}

func TestRapidJoinTurnReportsKeepsEverySource(t *testing.T) {
	reportKinds := []string{"question", "blocked", "done", "progress"}
	saidChoices := []string{"", "alpha", "beta", "gamma"}
	driftChoices := []string{"", "drift-a", "drift-b"}
	evidenceChoices := [][]string{nil, {"ev-1"}, {"ev-2"}, {"ev-1", "ev-2"}}
	shuffle := func(rt *rapid.T, label string, src []prompts.SuperviseEntry) []prompts.SuperviseEntry {
		out := slices.Clone(src)
		for i := len(out) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, label+"-"+strconv.Itoa(i))
			out[i], out[j] = out[j], out[i]
		}
		return out
	}

	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(2, 6).Draw(rt, "sources")
		var entries []prompts.SuperviseEntry
		bestRank := make(map[string]int, count)
		wantSaid := make(map[string]map[string]bool, count)
		wantEv := make(map[string]map[string]bool, count)
		for i := range count {
			id := strconv.Itoa(i + 1)
			stop := prompts.SuperviseEntry{
				ID: "task", Kind: "idle", TurnMachine: id, Machine: id,
				TurnWork: time.Unix(1, 0).UTC(), Session: "shared", AgentID: "shared", Detail: id,
			}
			entries = append(entries, stop)
			reportCount := rapid.IntRange(1, 4).Draw(rt, "reports-"+id)
			bestRank[id] = 99
			wantSaid[id] = map[string]bool{}
			wantEv[id] = map[string]bool{}
			for r := range reportCount {
				prefix := "r-" + id + "-" + strconv.Itoa(r)
				rk := rapid.SampledFrom(reportKinds).Draw(rt, prefix+"-kind")
				if rank := ReportRank(rk); rank < bestRank[id] {
					bestRank[id] = rank
				}
				report := stop
				report.Kind = "report"
				report.Report = rk
				report.Detail = ""
				report.Step = rapid.IntRange(0, 3).Draw(rt, prefix+"-step")
				report.Steps = rapid.IntRange(report.Step, 4).Draw(rt, prefix+"-steps")
				if rawSaid := rapid.SampledFrom(saidChoices).Draw(rt, prefix+"-said"); rawSaid != "" {
					// Scope every non-empty report text to its source id so any cross-source mixing or drop is caught.
					report.Said = "src" + id + ":" + rawSaid
					wantSaid[id][report.Said] = true
				}
				report.DriftCheck = rapid.SampledFrom(driftChoices).Draw(rt, prefix+"-drift")
				for _, rawEv := range rapid.SampledFrom(evidenceChoices).Draw(rt, prefix+"-ev") {
					scopedEv := "ev" + id + ":" + rawEv
					report.Evidence = append(report.Evidence, scopedEv)
					wantEv[id][scopedEv] = true
				}
				entries = append(entries, report)
			}
		}

		// Optionally add unmatched reports from other agents on the same task to verify they never join a stop.
		extraReports := rapid.IntRange(0, 2).Draw(rt, "unmatched-reports")
		wantUnmatched := make(map[string]prompts.SuperviseEntry, extraReports)
		for u := range extraReports {
			uid := "unmatched-" + strconv.Itoa(u)
			rawSaid := rapid.SampledFrom(saidChoices).Draw(rt, uid+"-said")
			said := ""
			if rawSaid != "" {
				said = uid + ":" + rawSaid
			}
			entry := prompts.SuperviseEntry{
				ID: "task", Kind: "report", Report: rapid.SampledFrom(reportKinds).Draw(rt, uid+"-kind"),
				TurnMachine: uid, Machine: uid, TurnWork: time.Unix(1, 0).UTC(),
				Session: uid, AgentID: uid, Said: said,
			}
			entries = append(entries, entry)
			wantUnmatched[uid] = entry
		}

		permA := shuffle(rt, "permA", entries)
		permB := shuffle(rt, "permB", entries)
		gotA := SortEntries(JoinTurnReports(permA))
		gotB := SortEntries(JoinTurnReports(permB))
		if !reflect.DeepEqual(gotA, gotB) {
			rt.Fatalf("joined+sorted output depended on arrival order:\npermA=%+v\npermB=%+v", gotA, gotB)
		}
		if len(gotA) != count+extraReports {
			rt.Fatalf("want %d entries (%d joined stops + %d unmatched reports), got %d: %+v",
				count+extraReports, count, extraReports, len(gotA), gotA)
		}
		seenStops := make(map[string]bool, count)
		seenUnmatched := make(map[string]bool, extraReports)
		for _, e := range gotA {
			switch e.Kind {
			case "idle":
				id := e.TurnMachine
				if seenStops[id] || e.Detail != id || ReportRank(e.Reported) != bestRank[id] {
					rt.Fatalf("stop source lost, duplicated, or wrong highest-priority report: %+v (want rank %d)", e, bestRank[id])
				}
				seenStops[id] = true

				// Verify complete, source-scoped retention of Said (no dropped own report, no foreign text mixed in).
				gotSaid := map[string]bool{}
				if e.Said != "" {
					for _, part := range strings.Split(e.Said, "\n—\n") {
						if !wantSaid[id][part] {
							rt.Fatalf("source %s stop received foreign or unexpected Said %q (full=%q, want=%v)", id, part, e.Said, wantSaid[id])
						}
						gotSaid[part] = true
					}
				}
				if !reflect.DeepEqual(gotSaid, wantSaid[id]) {
					rt.Fatalf("source %s stop dropped own Said: got=%v want=%v (full=%q)", id, gotSaid, wantSaid[id], e.Said)
				}

				// Verify complete, deduplicated, source-scoped retention of Evidence.
				gotEv := map[string]bool{}
				for _, ev := range e.Evidence {
					if !wantEv[id][ev] || gotEv[ev] {
						rt.Fatalf("source %s stop received foreign or duplicate Evidence %q (all=%v, want=%v)", id, ev, e.Evidence, wantEv[id])
					}
					gotEv[ev] = true
				}
				if !reflect.DeepEqual(gotEv, wantEv[id]) {
					rt.Fatalf("source %s stop dropped own Evidence: got=%v want=%v", id, gotEv, wantEv[id])
				}
			case "report":
				want, ok := wantUnmatched[e.TurnMachine]
				if !ok || seenUnmatched[e.TurnMachine] || e.Said != want.Said || e.Report != want.Report {
					rt.Fatalf("unexpected or corrupted unmatched report: got=%+v want=%+v", e, want)
				}
				seenUnmatched[e.TurnMachine] = true
			default:
				rt.Fatalf("unexpected entry kind %q: %+v", e.Kind, e)
			}
		}
		if len(seenStops) != count || len(seenUnmatched) != extraReports {
			rt.Fatalf("missing entries: stops=%d/%d unmatched=%d/%d (%+v)", len(seenStops), count, len(seenUnmatched), extraReports, gotA)
		}
	})
}

func TestRapidSortEntriesCanonicalAndPreservesCrossTaskOrder(t *testing.T) {
	kinds := []string{"report", "idle", "review", "unjudged", "interrupted"}
	reportKinds := []string{"question", "blocked", "done", "progress"}
	agents := []string{"worker", "helper", "peer"}
	machines := []string{"m1", "m2"}
	texts := []string{"", "msg-a", "msg-b"}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 10).Draw(rt, "entries")
		base := make([]prompts.SuperviseEntry, n)
		for i := range n {
			p := "e-" + strconv.Itoa(i)
			kind := rapid.SampledFrom(kinds).Draw(rt, p+"-kind")
			e := prompts.SuperviseEntry{
				ID:          "task-1",
				Kind:        kind,
				TurnMachine: rapid.SampledFrom(machines).Draw(rt, p+"-tm"),
				Machine:     rapid.SampledFrom(machines).Draw(rt, p+"-m"),
				AgentID:     rapid.SampledFrom(agents).Draw(rt, p+"-a"),
				Session:     rapid.SampledFrom(agents).Draw(rt, p+"-s"),
				Detail:      rapid.SampledFrom(texts).Draw(rt, p+"-d"),
				Said:        rapid.SampledFrom(texts).Draw(rt, p+"-said"),
			}
			if kind == "report" {
				e.Report = rapid.SampledFrom(reportKinds).Draw(rt, p+"-rep")
			}
			base[i] = e
		}
		permA := slices.Clone(base)
		permB := slices.Clone(base)
		for i := len(permA) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "pa-"+strconv.Itoa(i))
			permA[i], permA[j] = permA[j], permA[i]
		}
		for i := len(permB) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "pb-"+strconv.Itoa(i))
			permB[i], permB[j] = permB[j], permB[i]
		}
		gotA := SortEntries(permA)
		gotB := SortEntries(permB)
		if !reflect.DeepEqual(gotA, gotB) {
			rt.Fatalf("SortEntries depended on arrival order:\nA=%+v\nB=%+v", gotA, gotB)
		}

		// Interleave a second task's same-tier reports at fixed slots and verify cross-task
		// slot positions stay intact while task-1's entries still sort canonically.
		t1Count := rapid.IntRange(2, 5).Draw(rt, "cross-t1")
		t2Count := rapid.IntRange(1, 3).Draw(rt, "cross-t2")
		total := t1Count + t2Count
		var t1Entries []prompts.SuperviseEntry
		for i := range t1Count {
			p := "ct1-" + strconv.Itoa(i)
			t1Entries = append(t1Entries, prompts.SuperviseEntry{
				ID: "task-1", Kind: "report", Report: rapid.SampledFrom(reportKinds[:2]).Draw(rt, p+"-rep"),
				Machine: rapid.SampledFrom(machines).Draw(rt, p+"-m"), AgentID: rapid.SampledFrom(agents).Draw(rt, p+"-a"),
				Session: rapid.SampledFrom(agents).Draw(rt, p+"-s"), Said: rapid.SampledFrom(texts).Draw(rt, p+"-said"),
			})
		}
		isT2 := make([]bool, total)
		for i := range t2Count {
			isT2[i] = true
		}
		for i := total - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "slot-"+strconv.Itoa(i))
			isT2[i], isT2[j] = isT2[j], isT2[i]
		}
		t1PermA := slices.Clone(t1Entries)
		t1PermB := slices.Clone(t1Entries)
		for i := len(t1PermA) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "cpa-"+strconv.Itoa(i))
			t1PermA[i], t1PermA[j] = t1PermA[j], t1PermA[i]
		}
		for i := len(t1PermB) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "cpb-"+strconv.Itoa(i))
			t1PermB[i], t1PermB[j] = t1PermB[j], t1PermB[i]
		}
		buildMixed := func(t1 []prompts.SuperviseEntry) []prompts.SuperviseEntry {
			out := make([]prompts.SuperviseEntry, total)
			k1, k2 := 0, 0
			for i := range total {
				if isT2[i] {
					out[i] = prompts.SuperviseEntry{ID: "task-2", Kind: "report", Report: "blocked", AgentID: "other-" + strconv.Itoa(k2)}
					k2++
				} else {
					out[i] = t1[k1]
					k1++
				}
			}
			return out
		}
		mixedA := SortEntries(buildMixed(t1PermA))
		mixedB := SortEntries(buildMixed(t1PermB))
		if !reflect.DeepEqual(mixedA, mixedB) {
			rt.Fatalf("mixed cross-task SortEntries depended on task-1 arrival order:\nA=%+v\nB=%+v", mixedA, mixedB)
		}
		for i := range total {
			if isT2[i] && mixedA[i].ID != "task-2" {
				rt.Fatalf("cross-task slot %d moved: got %+v", i, mixedA[i])
			}
		}
	})
}

func TestRapidPendingExtractionDeterministicOrder(t *testing.T) {
	type item struct {
		id string
	}
	rapid.Check(t, func(rt *rapid.T) {
		keys := rapid.SliceOfNDistinct(rapid.StringMatching(`[a-z0-9]{1,8}`), 1, 12, func(s string) string { return s }).Draw(rt, "keys")
		pending := make(map[string]item, len(keys))
		for _, k := range keys {
			pending[k] = item{id: k}
		}
		want := slices.Clone(keys)
		slices.Sort(want)

		var saving map[string]bool
		gathered := Gather(pending, &saving, time.Unix(10, 0), func(item) time.Time { return time.Time{} }, func(item) {}, func(g item) (item, bool) { return g, false })
		taken, held := TakeDue(pending, nil, func(g item) (item, bool) { return g, false }, func(item) bool { return false }, func(g item) item { return g })
		released := ReleaseBatch(nil, pending, time.Unix(10, 0), true, func(g item) string { return g.id }, func(item) (bool, time.Time) { return true, time.Time{} }, func(_, b []item) []item { return b })
		if len(held) != 0 || len(gathered) != len(want) || len(taken) != len(want) || len(released) != len(want) {
			rt.Fatalf("unexpected extraction counts: want=%d gathered=%d taken=%d released=%d held=%d", len(want), len(gathered), len(taken), len(released), len(held))
		}
		for i, id := range want {
			if gathered[i].id != id || taken[i].id != id || released[i].id != id {
				rt.Fatalf("index %d: want %q, got gathered=%q taken=%q released=%q", i, id, gathered[i].id, taken[i].id, released[i].id)
			}
		}
	})
}

func TestSortEntriesDeterministicAcrossSameTaskPermutations(t *testing.T) {
	q := prompts.SuperviseEntry{ID: "todo_stop", Kind: "report", Report: "question", TurnMachine: "server", Machine: "server", Session: "worker", AgentID: "worker", Said: "worker question"}
	b := prompts.SuperviseEntry{ID: "todo_stop", Kind: "report", Report: "blocked", TurnMachine: "server", Machine: "server", Session: "helper", AgentID: "helper", Said: "helper blocked"}
	s := prompts.SuperviseEntry{ID: "todo_stop", Kind: "idle", TurnMachine: "server", Machine: "server", Session: "worker", AgentID: "worker", Detail: "not done"}

	perms := [][]prompts.SuperviseEntry{
		{s, q, b}, {s, b, q}, {q, s, b}, {q, b, s}, {b, s, q}, {b, q, s},
	}
	want := []prompts.SuperviseEntry{q, b, s}
	for i, perm := range perms {
		got := SortEntries(append([]prompts.SuperviseEntry(nil), perm...))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("perm %d: got %+v, want %+v", i, got, want)
		}
	}

	// Same-kind multi-agent reports on one task also sort deterministically, while cross-task order stays intact.
	otherTask := prompts.SuperviseEntry{ID: "todo_other", Kind: "report", Report: "blocked", Machine: "server", Session: "peer", AgentID: "peer", Said: "peer blocked"}
	qHelper := prompts.SuperviseEntry{ID: "todo_stop", Kind: "report", Report: "question", TurnMachine: "server", Machine: "server", Session: "helper", AgentID: "helper", Said: "helper question"}
	inA := []prompts.SuperviseEntry{q, otherTask, qHelper}
	inB := []prompts.SuperviseEntry{qHelper, otherTask, q}
	gotA := SortEntries(inA)
	gotB := SortEntries(inB)
	if !reflect.DeepEqual(gotA, gotB) || gotA[0].AgentID != "helper" || gotA[1].ID != "todo_other" || gotA[2].AgentID != "worker" {
		t.Fatalf("same-task tie-breaking or cross-task preservation failed:\nA=%+v\nB=%+v", gotA, gotB)
	}
}

func TestJoinTurnReportsDeterministicAcrossReportPermutations(t *testing.T) {
	work := time.Unix(1, 0).UTC()
	s := prompts.SuperviseEntry{ID: "todo_stop", Kind: "idle", TurnMachine: "server", TurnWork: work, Session: "worker", AgentID: "worker", Detail: "not done"}
	q := prompts.SuperviseEntry{ID: "todo_stop", Kind: "report", Report: "question", TurnMachine: "server", TurnWork: work, Session: "worker", AgentID: "worker", Said: "question text", Evidence: []string{"ev-q"}}
	b := prompts.SuperviseEntry{ID: "todo_stop", Kind: "report", Report: "blocked", TurnMachine: "server", TurnWork: work, Session: "worker", AgentID: "worker", Said: "blocked text", Evidence: []string{"ev-b"}}

	perms := [][]prompts.SuperviseEntry{
		{s, q, b}, {s, b, q}, {q, s, b}, {q, b, s}, {b, s, q}, {b, q, s},
	}
	var baseline []prompts.SuperviseEntry
	for i, perm := range perms {
		got := JoinTurnReports(perm)
		if len(got) != 1 || got[0].Reported != "question" || got[0].Said != "question text\n—\nblocked text" {
			t.Fatalf("perm %d: unexpected joined result: %+v", i, got)
		}
		if i == 0 {
			baseline = got
		} else if !reflect.DeepEqual(got, baseline) {
			t.Errorf("perm %d differed from perm 0:\ngot=%+v\nwant=%+v", i, got, baseline)
		}
	}
}

func TestPendingExtractionDeterministicOrder(t *testing.T) {
	type item struct {
		id     string
		queued bool
	}
	wantIDs := []string{"a", "b", "c", "d", "e"}
	for run := range 20 {
		pending := map[string]item{
			"c": {id: "c"}, "a": {id: "a"}, "e": {id: "e"}, "b": {id: "b"}, "d": {id: "d"},
		}
		var saving map[string]bool
		gathered := Gather(pending, &saving, time.Unix(10, 0), func(item) time.Time { return time.Time{} }, func(item) {}, func(g item) (item, bool) { return g, false })
		taken, held := TakeDue(pending, nil, func(g item) (item, bool) { return g, false }, func(item) bool { return false }, func(g item) item { return g })
		if len(held) != 0 {
			t.Fatalf("run %d: unexpected held items: %+v", run, held)
		}
		for i, want := range wantIDs {
			if gathered[i].id != want || taken[i].id != want {
				t.Fatalf("run %d: non-deterministic order: gathered=%+v taken=%+v", run, gathered, taken)
			}
		}
		released := ReleaseBatch(nil, pending, time.Unix(10, 0), true, func(g item) string { return g.id }, func(item) (bool, time.Time) { return true, time.Time{} }, func(_, b []item) []item { return b })
		for i, want := range wantIDs {
			if released[i].id != want {
				t.Fatalf("run %d: ReleaseBatch non-deterministic order: %+v", run, released)
			}
		}
	}

	orig := []item{{id: "a"}, {id: "b"}}
	marked := MarkQueued(orig, func(g *item) { g.queued = true })
	if orig[0].queued || orig[1].queued || !marked[0].queued || !marked[1].queued {
		t.Fatalf("MarkQueued mutated input or failed to mark copy: orig=%+v marked=%+v", orig, marked)
	}
}
