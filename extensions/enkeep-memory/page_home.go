package main

// PR 1 home page and shared read-only summaries for the redesigned information architecture.
//
// The home page answers three questions in order: how the assistant understands me, what
// rules it follows, and which small set of changes deserves attention now. Low-frequency
// operations live on the manage page (page_manage.go); the facet distribution and its
// cards live on the topics tab (page_topics.go).

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// proposalPriority is the small set worth a person's attention on the home page and the
// overview card. It is the union of the four high-leverage kinds and high-risk proposals,
// so a proposal is counted once even when both hold. Later (shelved) proposals never join.
// It is the Priority group of the shared review classification.
func (a *app) proposalPriority(st *store.State) []*store.Proposal {
	return a.reviewGroupsClassify(st).Priority
}

// lastDailyDay skips previews and unfinished runs, as Curator.Publish does.
func lastDailyDay(st *store.State) string {
	if st == nil {
		return ""
	}
	for i := len(st.Runs) - 1; i >= 0; i-- {
		if r := st.Runs[i]; r != nil && r.Kind == "daily" && !r.DryRun && r.Finished != "" && r.Period != "" {
			return r.Period
		}
	}
	return ""
}

func (a *app) lastUpdatedDay(st *store.State) string { return lastDailyDay(st) }

func lastDailyFinished(st *store.State) time.Time {
	var latest time.Time
	if st == nil {
		return latest
	}
	for _, r := range st.Runs {
		if r == nil || r.Kind != "daily" || r.DryRun || r.Finished == "" {
			continue
		}
		if finished, err := time.Parse(time.RFC3339, r.Finished); err == nil && finished.After(latest) {
			latest = finished
		}
	}
	return latest
}

func (a *app) curationRunning() bool {
	if a.c != nil && a.c.Live != nil {
		if _, ok := a.c.Live.Progress(); ok {
			return true
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running != ""
}

func (a *app) curationStatus(t tr, st *store.State) string {
	dailyAt := ""
	paused := false
	now := time.Now()
	if a.c != nil {
		cfg := a.c.Config()
		dailyAt, paused = cfg.DailyAt, cfg.PauseBackground
		if a.c.Loc != nil {
			now = now.In(a.c.Loc)
		}
	}
	return curationStatusAt(t, st, dailyAt, paused, a.curationRunning(), now)
}

func curationStatusAt(t tr, st *store.State, dailyAt string, paused, running bool, now time.Time) string {
	day := lastDailyDay(st)
	finished := lastDailyFinished(st)
	expected := expectedDailyPeriod(now, dailyAt)
	behind := day == "" || (expected != "" && day < expected)
	state := t.s("自动整理开着", "automatic curation is on")
	switch {
	case running:
		state = t.s("正在整理", "curating now")
	case paused:
		state = t.s("自动整理现在暂停着", "automatic curation is paused")
	case dailyAt == "":
		state = t.s("自动整理现在关着", "automatic curation is off")
	case modelPauseActive(st):
		state = t.s("自动整理在等模型恢复", "automatic curation is waiting for the model")
	case day == "":
		state = t.s("还没整理过，等下一次自动整理", "no daily run yet; waiting for the next automatic run")
	case now.Sub(finished) > 36*time.Hour:
		state = t.s("自动整理现在停着", "automatic curation has stalled")
	case behind:
		state = t.s("自动整理开着，还差前面几天", "automatic curation is on; earlier days are still catching up")
	}
	if day == "" {
		return state
	}
	date := day
	if !t.en {
		if d, err := time.Parse("2006-01-02", day); err == nil {
			date = fmt.Sprintf("%d月%d日", d.Month(), d.Day())
		}
	}
	return t.f("内容整理到 %s，%s", "Curated through %s; %s", date, state)
}

func expectedDailyPeriod(now time.Time, at string) string {
	h, m, ok := strings.Cut(at, ":")
	hour, errH := strconv.Atoi(h)
	minute, errM := strconv.Atoi(m)
	if !ok || errH != nil || errM != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return ""
	}
	runAt := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
	period := now.AddDate(0, 0, -1)
	if now.Before(runAt) {
		period = period.AddDate(0, 0, -1)
	}
	return period.Format("2006-01-02")
}

// homeHeader is the top summary and the single user-facing curation-progress sentence.
func (a *app) homeHeader(t tr, st *store.State) wire.Component {
	title := t.s("助手如何理解我", "How I understand you")
	sub := t.s("还没有形成概述：日常对话和确认记忆后，这里会出现一段简短描述。",
		"No summary yet: a short description appears as chats and confirmed memories accumulate.")
	if pt := a.portraitSnapshot(st); pt != nil && strings.TrimSpace(pt.BioOverview) != "" {
		sub = short(pt.BioOverview, 120)
	} else if sum := a.profileSnapshot(st); sum != nil && strings.TrimSpace(sum.Overview) != "" {
		sub = short(sum.Overview, 120)
	}
	facts := []wire.Fact{{Label: t.s("整理进度", "Progress"), Value: a.curationStatus(t, st)}}
	return wire.Component{Type: wire.ComponentHeader, Title: title, Subtitle: sub, Facts: facts}
}

// homeEntryGrid are the two primary entry cards: about me and assistant rules.
func (a *app) homeEntryGrid(t tr, st *store.State) wire.Component {
	pt := a.portraitSnapshot(st)
	guardrails, portraitClaims, portraitPending := 0, 0, 0
	if pt != nil {
		guardrails = pt.GuardrailCount
		portraitClaims = max(0, pt.ConfirmedCount-pt.GuardrailCount)
		portraitPending = pt.ProposedCount
	}
	portraitSub := t.s("查看个人描述，纠正助手的误解", "Review what the assistant believes about you")
	portraitValue := ""
	if guardrails+portraitClaims > 0 {
		portraitValue = fmt.Sprint(guardrails + portraitClaims)
		portraitSub = t.f("%d 条边界和个人描述", "%d boundaries and descriptions", guardrails+portraitClaims)
	}
	portraitBadge := &wire.Badge{Text: t.s("待确认", "Pending"), Tone: wire.ToneCaution}
	if portraitPending == 0 {
		portraitBadge = nil
	} else {
		portraitBadge.Text = fmt.Sprint(portraitPending)
	}

	hard, active, _, _, promoteDue := ledgerCounts(a.reviewLedger())
	ruleSub := t.s("查看和修改助手应遵守的要求", "Review and change what the assistant should follow")
	ruleValue := ""
	if hard+active > 0 {
		ruleValue = fmt.Sprint(hard + active)
		ruleSub = t.f("%d 条正在生效的要求", "%d requirements in effect", hard+active)
	}
	ruleBadge := &wire.Badge{Text: t.s("建议设为必须遵守", "Suggested required"), Tone: wire.ToneCaution}
	if promoteDue == 0 {
		ruleBadge = nil
	} else {
		ruleBadge.Text = fmt.Sprint(promoteDue)
	}

	return wire.Component{Type: wire.ComponentGrid, MaxColumns: 2, Tiles: []wire.Tile{
		{
			Title: t.s("我的画像", "About me"), Subtitle: portraitSub, Value: portraitValue, Badge: portraitBadge,
			Action: ext.Open("open:portrait", "", page{Tab: tabStart, Open: "portrait"}, t.s("我的画像", "About me")),
		},
		{
			Title: t.s("助手规则", "Assistant rules"), Subtitle: ruleSub, Value: ruleValue, Badge: ruleBadge,
			Action: ext.Open("open:ledger", "", page{Tab: tabStart, Open: "ledger"}, t.s("助手规则", "Assistant rules")),
		},
	}}
}

// prioritySection is the single "review first" reminder. It disappears when there is
// nothing high-impact, so a quiet state does not manufacture an alert.
func (a *app) prioritySection(t tr, st *store.State) wire.Section {
	n := len(a.proposalPriority(st))
	if n == 0 {
		return wire.Section{}
	}
	return wire.Section{Title: t.s("建议先看", "Review first"), Items: []wire.Component{
		row(
			t.f("有 %d 条变化可能影响今后的回答", "%d changes may affect future answers", n),
			t.s("查看依据后逐条决定", "Review the evidence and decide one by one"),
			&wire.Badge{Text: fmt.Sprint(n), Tone: wire.ToneCaution},
			ext.Open("open:review", "", page{Tab: tabReview, Show: reviewPriority}, t.s("建议先看", "Review first")),
		),
	}}
}

// onboardingHomeSection shows the first-run questions only while they are unanswered and
// not skipped. Once answered or skipped it leaves the home page entirely; the manage page
// keeps the entry under initial preferences.
func onboardingHomeSection(t tr, st *store.State) wire.Section {
	if !entry.On(st.Switches, entry.K12Onboarding) {
		return wire.Section{}
	}
	ob := st.Onboarding
	if ob != nil && (ob.At != "" || ob.Skipped) {
		return wire.Section{}
	}
	return wire.Section{Title: t.s("让助手更了解你", "Help the assistant understand you"),
		Footer: t.s("回答三个问题，告诉助手你希望它如何与你合作。以后随时可以在管理记忆里修改或跳过。",
			"Answer three questions about how you want the assistant to work with you. Change or skip them any time in Manage memory."),
		Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.s("回答问题", "Answer"), Action: ext.Open("open:onboarding", "", page{Tab: tabStart, Open: "onboarding"}, t.s("三个问题", "Three questions"))},
			button(t.s("跳过", "Skip"), "ob:skip", ""),
		}}
}

// backfillSection is the historical replay progress, kept at the top while the first
// backfill has not finished.
func backfillSection(t tr, st *store.State) wire.Section {
	b := st.Backfill
	if b == nil || b.Finished != "" {
		return wire.Section{}
	}
	total, done := daysBetween(b.From, b.To), daysBetween(b.From, b.Next)-1
	if b.Next == "" {
		done = total
	}
	ratio := 0.0
	if total > 0 {
		ratio = float64(max(0, done)) / float64(total)
	}
	return wire.Section{Title: t.s("正在整理你的历史记录", "Reading your history"),
		Footer: t.s("整理完成前不会把内容发给助手；这里显示已读到哪一天。", "Nothing is sent to the assistant until this finishes; the line shows the day reached."),
		Items: []wire.Component{{Type: wire.ComponentProgress,
			Label: t.f("%s 到 %s，已读到 %s（%d / %d 天）", "%s to %s, now at %s (%d / %d days)", b.From, b.To, b.Next, max(0, done), total),
			Ratio: &ratio}}}
}

// homeSections builds the redesigned start page. The run/error head items are appended by
// v4List. It never reads the managed rulebook catalog and never lists the source/exit
// diagnostics: those live on the manage page.
func (a *app) homeSections(ctx context.Context, t tr, st *store.State) []wire.Section {
	var out []wire.Section
	if sec := backfillSection(t, st); len(sec.Items) > 0 {
		out = append(out, sec)
	}
	if sec := onboardingHomeSection(t, st); len(sec.Items) > 0 {
		out = append(out, sec)
	}
	out = append(out, wire.Section{Items: []wire.Component{a.homeHeader(t, st)}})
	out = append(out, wire.Section{Items: []wire.Component{a.homeEntryGrid(t, st)}})
	if sec := a.prioritySection(t, st); len(sec.Items) > 0 {
		out = append(out, sec)
	}
	// A quiet, successful state needs no extra sections beyond the two entries and the
	// secondary links; the manage page carries sources, exits and diagnostics.
	out = append(out, moreSection(t))
	return out
}

// todayCard builds the compact overview card. The host caps an overview card at two
// sections and twelve components, so the whole card stays at one header plus one stat grid
// and an optional open entry.
func (a *app) todayCard(t tr, st *store.State, version int) *wire.View {
	priority := len(a.proposalPriority(st))
	updated := lastDailyDay(st)
	if updated == "" {
		updated = t.s("还没运行", "not run yet")
	}
	head := wire.Component{Type: wire.ComponentHeader, Title: t.s("enkeep 记忆", "enkeep memory"),
		Subtitle: a.curationStatus(t, st)}
	stats := []wire.Stat{
		{Label: t.s("建议先看", "Review first"), Value: fmt.Sprint(priority), Tone: toneForCount(priority)},
		{Label: t.s("最近整理", "Updated"), Value: updated},
	}
	items := []wire.Component{{Type: wire.ComponentStatGrid, Stats: stats}}
	// The manifest opens Home. An older SDK would render the full page inside this card.
	if !legacyUI(version) {
		items = append(items, row(t.s("打开记忆", "Open memory"), "", nil,
			ext.Open("open:home", "enkeep-memory", page{Tab: tabStart}, head.Title)))
	}
	return &wire.View{Sections: []wire.Section{
		{Items: []wire.Component{head}},
		{Items: items},
	}}
}

func toneForCount(n int) string {
	if n > 0 {
		return wire.ToneCaution
	}
	return wire.TonePositive
}
