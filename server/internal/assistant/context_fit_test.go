//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFitSnapshotLeavesASmallSnapshotAlone(t *testing.T) {
	s := prompts.Snapshot{Now: fitNow, Zone: "Asia/Shanghai",
		Needs:    []prompts.SnapshotAgent{{Label: "assistant › a", Machine: "build-1", Session: "s1", Line: "在等"}},
		Routines: []prompts.SnapshotRoutine{{Label: "早报", Rule: "每天 09:00"}}, RoutinesTotal: 1}
	if got, want := fitSnapshot(s), prompts.RenderSnapshot(s); got != want {
		t.Fatalf("a snapshot under the budget changed:\n%s\nwant\n%s", got, want)
	}
}

func TestSnapshotDoneAndMutedStayCounts(t *testing.T) {
	s := prompts.Snapshot{Now: fitNow, Zone: "Asia/Shanghai",
		Needs:    []prompts.SnapshotAgent{{Label: "等你批准发布", Machine: "build-1", Session: "need-1", Line: "可以合并吗"}},
		Awaiting: []prompts.SnapshotAgent{{Label: "看过还没回复", Machine: "build-1", Session: "wait-1", Line: "选哪个方案"}},
		Done:     []prompts.SnapshotAgent{{Label: "已经修完的登录问题", Machine: "build-2", Session: "done-1", Line: "测试通过"}},
		Muted:    []prompts.SnapshotAgent{{Label: "已经屏蔽的巡检", Machine: "build-3", Session: "mute-1", Line: "没有新事"}},
		Working:  []prompts.SnapshotAgent{{Label: "后台在跑的编译", Machine: "build-4", Session: "work-1", Ultracode: "on"}}}
	got := fitSnapshot(s)
	for _, want := range []string{
		"- Agents：需要你 1 个，完成未看 0 个，工作中 1 个（详情用 agents_list）",
		"  - 做完的（24 小时内）：1 个，agents_list state=done 查",
		"  - 已屏蔽（用户关了它们的通知，上面的数不算它们；别主动提，问到再说）：1 个，agents_list state=muted 查",
		"等你批准发布", "看过还没回复", "可以合并吗", "选哪个方案",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"已经修完的登录问题", "已经屏蔽的巡检", "后台在跑的编译", "  - 工作中：", "done-1", "mute-1", "work-1", "测试通过", "没有新事"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("done, muted or working details stayed in an under-budget snapshot (%q):\n%s", unwanted, got)
		}
	}
}

// Over the budget, sections are left out until it fits, and what waits for the user stays.
func TestFitSnapshotStaysInBudget(t *testing.T) {
	s := bigSnapshot(fitNow)
	if n := runes(prompts.RenderSnapshot(s)); n <= snapshotBudget {
		t.Fatalf("the fixture has to be over the budget to prove anything (%d characters)", n)
	}
	got := fitSnapshot(s)
	if n := runes(got); n > snapshotBudget {
		t.Fatalf("the fitted snapshot has %d characters, the budget is %d", n, snapshotBudget)
	}
	if strings.Contains(got, strings.TrimSpace(prompts.SnapshotCut())) {
		t.Fatalf("leaving sections out should have been enough, it was cut:\n%s", got)
	}
	for _, want := range []string{"  - 需要你：", "  - 在问用户、用户看过还没回的", "等用户点「开始」的计划", "没成功的定时任务",
		"@我：", "周会"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q, which is never left out, is missing:\n%s", want, got)
		}
	}
	if strings.Count(got, "session_id=01a1c3f3") < 6+4 {
		t.Errorf("an agent waiting for the user went missing:\n%s", got)
	}
}

// A section left out keeps its heading and its count, and says where the rest is: never "none", never a count of 0,
// and never gone (the node sends only what changed, so a missing section would read as unchanged).
func TestFitSnapshotKeepsCountsOfWhatItLeavesOut(t *testing.T) {
	got := fitSnapshot(bigSnapshot(fitNow))
	for _, want := range []string{
		"- Agents：需要你 6 个，完成未看 6 个，工作中 12 个",
		"  - 做完的（24 小时内）：20 个，agents_list state=done 查",
		"  - 已屏蔽（用户关了它们的通知，上面的数不算它们；别主动提，问到再说）：4 个，agents_list state=muted 查",
		"- 已安排的跟进：11 个，这份快照放不下，没列出来，要看用 list_followups",
		"- 知识库（kb_get 看详情）：这份快照放不下",
		"- 飞书未读会话 2 个",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	for _, wrong := range []string{"已安排的跟进：没有", "飞书：没有未读", "工作中 0 个", "完成未看 0 个"} {
		if strings.Contains(got, wrong) {
			t.Errorf("a section left out reads as empty (%q):\n%s", wrong, got)
		}
	}
}

// The free text a snapshot carries is cut where it is taken, so one long line cannot crowd the rest out (clip adds
// its ellipsis after the limit).
func TestSnapshotSourcesClipFreeText(t *testing.T) {
	long := strings.Repeat("一段很长的话\n", 100)
	if p := snapshotPlan(proto.Session{Plan: &proto.PlanInfo{Done: 1, Total: 3, Current: long}}); runes(p.Current) > 61 || strings.Contains(p.Current, "\n") {
		t.Errorf("plan step kept %d characters: %q", runes(p.Current), p.Current)
	}
	var task prompts.SnapshotTask
	reported(&task, &TaskProgress{Kind: "progress", Text: long, At: fitNow}, proto.Session{}, fitNow.Location())
	if runes(task.Reported.Text) > 161 || strings.Contains(task.Reported.Text, "\n") {
		t.Errorf("report kept %d characters: %q", runes(task.Reported.Text), task.Reported.Text)
	}
	got := snapshotTask(Todo{ID: "todo_1", Title: long}, "working", []proto.Session{{SessionID: "s1", State: proto.StateWorking, Activity: long}}, fitNow)
	if runes(got.Title) > 61 || runes(got.Doing) > 81 {
		t.Errorf("task kept a %d-character title and a %d-character step", runes(got.Title), runes(got.Doing))
	}
}
