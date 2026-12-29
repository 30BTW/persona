package supervisequeue

import (
	"reflect"
	"strconv"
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
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(2, 8).Draw(rt, "sources")
		var entries []prompts.SuperviseEntry
		for i := range count {
			id := strconv.Itoa(i + 1)
			stop := prompts.SuperviseEntry{ID: "task", Kind: "idle", TurnMachine: id, TurnWork: time.Unix(1, 0), Session: "shared", AgentID: "shared", Detail: id}
			report := stop
			report.Kind, report.Report, report.Said = "report", "question", id
			entries = append(entries, stop, report)
		}
		for i := len(entries) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "position-"+strconv.Itoa(i))
			entries[i], entries[j] = entries[j], entries[i]
		}
		got := JoinTurnReports(entries)
		if len(got) != count {
			rt.Fatalf("want %d joined entries, got %+v", count, got)
		}
		seen := make(map[string]bool, count)
		for _, e := range got {
			if e.Kind != "idle" || e.Reported != "question" || e.Said != e.Detail || e.Detail != e.TurnMachine || seen[e.TurnMachine] {
				rt.Fatalf("source lost, duplicated, or mixed: %+v", got)
			}
			seen[e.TurnMachine] = true
		}
	})
}
