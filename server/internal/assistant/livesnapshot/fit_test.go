package livesnapshot

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

const snapshotBudget = 6000

var fitNow = time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)

func fitSnapshot(s prompts.Snapshot) string { return Fit(s, snapshotBudget) }

func runes(s string) int { return utf8.RuneCountInString(s) }

func allSnapshotSections() prompts.Snapshot {
	return prompts.Snapshot{
		Now: fitNow, Zone: "UTC",
		Notified:         []prompts.SnapshotNotified{{At: fitNow, Title: "Recent notice"}},
		Waiting:          []prompts.SnapshotAgent{{Label: "Waiting agent"}},
		Routines:         []prompts.SnapshotRoutine{{Label: "Daily check"}},
		FollowingEnabled: true,
		Following:        []prompts.SnapshotFollowing{{Title: "Inbox follow-up"}}, FollowingTotal: 1,
		Followups:       []prompts.SnapshotFollowup{{Label: "Reminder", At: fitNow}},
		KB:              "Reference notes\n",
		Asked:           []prompts.SnapshotAsked{{TodoID: "todo_question", Question: "Choose a date"}},
		Unaccepted:      []prompts.SnapshotAccept{{Title: "Review", Since: fitNow}},
		OpenTodos:       []prompts.SnapshotOpenTodo{{ID: "todo_example", Title: "Example"}},
		OpenTodosLoaded: true, OpenTodosTotal: 1,
		Tasks:     []prompts.SnapshotTask{{ID: "todo_example", Title: "Example", Unstarted: true}},
		Approvals: []prompts.SnapshotApproval{{ID: "todo_approval", Title: "Approval"}},
	}
}

// Every section the template can leave out is in the order fitSnapshot goes by, and leaving it out shows: a new
// SnapshotOmit field the order forgets, or the template ignores, fails here.
func TestFitSnapshotCoversEverySection(t *testing.T) {
	full := allSnapshotSections()
	var all prompts.SnapshotOmit
	for _, omit := range snapshotOmits {
		before := all
		omit(&all)
		if all == before {
			t.Error("an entry of snapshotOmits leaves nothing out")
		}
		one := prompts.SnapshotOmit{}
		omit(&one)
		s := full
		s.Omit = one
		if prompts.RenderSnapshot(s) == prompts.RenderSnapshot(full) {
			t.Errorf("the template ignores %+v (or the fixture does not reach its section)", one)
		}
	}
	v := reflect.ValueOf(all)
	for i := range v.NumField() {
		if !v.Field(i).Bool() {
			t.Errorf("SnapshotOmit.%s is in no entry of snapshotOmits", v.Type().Field(i).Name)
		}
	}
}

// The last section left out is the one that makes it fit: it renders, it does not fall through to the cut (#3203:
// the cut sliced past the end of a short block and panicked).
func TestFitSnapshotWhenTheLastOmitFits(t *testing.T) {
	approvals := make([]prompts.SnapshotApproval, 40)
	for i := range approvals {
		approvals[i] = prompts.SnapshotApproval{ID: "todo_9", Title: strings.Repeat("上线新版发布流程", 25), Stage: "CI 绿", Gate: "等你点头"}
	}
	s := prompts.Snapshot{Now: fitNow, Zone: "UTC", Approvals: approvals}
	got := fitSnapshot(s)
	if n := runes(got); n > snapshotBudget {
		t.Fatalf("%d characters, the budget is %d", n, snapshotBudget)
	}
	if !strings.Contains(got, "- 等用户点头才能上线的（40 件；合到一起一次列给用户批，别一件件问）：这份快照放不下") {
		t.Fatalf("the approvals were not left out with their count:\n%s", got)
	}
	if strings.Contains(got, strings.TrimSpace(prompts.SnapshotCut())) {
		t.Fatalf("it fits once the approvals are out, but it was cut:\n%s", got)
	}
}

// What no section can be left out of is cut, within the budget with the line that says so, at a rune boundary; the
// agents waiting for the user, which come first, stay.
func TestFitSnapshotCutsWhatCannotBeLeftOut(t *testing.T) {
	long := strings.Repeat("等你决定先发哪个版本", 800) // 8000 characters
	for name, s := range map[string]prompts.Snapshot{
		"needs you": {Now: fitNow, Zone: "UTC",
			Needs:    []prompts.SnapshotAgent{{Label: "assistant › a", Machine: "m", Session: "s1", Line: "在等你"}},
			Awaiting: []prompts.SnapshotAgent{{Label: "assistant › b", Machine: "m", Session: "s2", Line: long}}},
		"one line": {Now: fitNow, Zone: "UTC", Needs: []prompts.SnapshotAgent{{Label: "assistant › a", Machine: "m", Session: "s1", Line: long}}},
	} {
		got := fitSnapshot(s)
		if n := runes(got); n > snapshotBudget {
			t.Errorf("%s: %d characters, the budget is %d", name, n, snapshotBudget)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: cut inside a character", name)
		}
		if !strings.HasSuffix(got, "\n"+prompts.SnapshotCut()) {
			t.Errorf("%s: does not end with the line saying it was cut:\n%s", name, got)
		}
		if !strings.Contains(got, "session_id=s1") {
			t.Errorf("%s: the agent waiting for the user was cut:\n%s", name, got)
		}
	}
}

func TestFitSnapshotHardCutKeepsOpenTodoCountAndEntrance(t *testing.T) {
	s := prompts.Snapshot{
		Now: fitNow, Zone: "UTC", OpenTodosLoaded: true, OpenTodosTotal: 26,
		Needs: []prompts.SnapshotAgent{{Label: "waiting agent", Machine: "m", Session: "s1", Line: strings.Repeat("urgent detail ", 1000)}},
	}
	got := fitSnapshot(s)
	if n := runes(got); n > snapshotBudget {
		t.Fatalf("snapshot has %d characters, budget is %d", n, snapshotBudget)
	}
	if !strings.HasSuffix(got, "\n"+prompts.SnapshotCut()) {
		t.Fatalf("fixture did not exercise the hard cut:\n%s", got)
	}
	if !strings.Contains(got, "开放任务：共 26 件（完整列表用 task_list）") {
		t.Fatalf("the hard cut lost the protected open-todo summary:\n%s", got)
	}
}

// fitSnapshot gets the cached snapshot's lists, which every message renders at the same time: it changes none of
// them.
func TestFitSnapshotLeavesTheCachedSnapshotAlone(t *testing.T) {
	cached := allSnapshotSections()
	before := allSnapshotSections()
	cached.KB = strings.Repeat(cached.KB, 500)
	before.KB = cached.KB
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { fitSnapshot(cached) })
	}
	wg.Wait()
	if !reflect.DeepEqual(cached, before) {
		t.Fatal("fitting changed the cached snapshot")
	}
}

func TestFitSnapshotFoldsUnstartedBeforeKnowledgeAndRoutines(t *testing.T) {
	base := prompts.Snapshot{Now: fitNow, Zone: "UTC", OpenTodosLoaded: true, OpenTodosTotal: 4,
		KB: "Reference notes\n", Routines: []prompts.SnapshotRoutine{{Label: "Daily check", Rule: "09:00"}},
		Tasks: []prompts.SnapshotTask{{ID: "todo_working", Title: "Current work", State: "Working"}}, UnstartedHidden: 3}
	want := prompts.RenderSnapshot(base)
	snap := base
	snap.UnstartedHidden = 2
	snap.Tasks = append(slices.Clone(base.Tasks), prompts.SnapshotTask{ID: "todo_preview", Title: "Optional work", Unstarted: true})
	snap.OpenTodos = []prompts.SnapshotOpenTodo{{ID: "todo_preview", Title: "Optional work"}}
	if got := Fit(snap, runes(want)); got != want {
		t.Fatalf("expected only the unstarted preview to be folded:\n%s\nwant:\n%s", got, want)
	}
}
