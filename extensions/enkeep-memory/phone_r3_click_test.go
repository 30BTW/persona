package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// These fixtures are synthetic; no real quotation or person record is used here.

func r3Push(t *testing.T, a *app, v *wire.View, actionID string) (page, *wire.View) {
	t.Helper()
	c := findActionComponent(v, actionID)
	if c == nil || c.Action == nil || c.Action.Push == nil {
		t.Fatalf("missing push action %s", actionID)
	}
	var next page
	if err := json.Unmarshal([]byte(c.Action.Push.State), &next); err != nil {
		t.Fatal(err)
	}
	nv, _ := render(t, a, next, "zh-Hans")
	return next, nv
}

func r3Do(t *testing.T, a *app, s page, v *wire.View, actionID string, values map[string]string) (page, *wire.View) {
	t.Helper()
	merged := map[string]string{}
	if c := findActionComponent(v, actionID); c != nil && c.Action != nil {
		for k, val := range c.Action.Values {
			merged[k] = val
		}
	}
	for k, val := range values {
		merged[k] = val
	}
	_, next := act(t, a, s, actionID, merged, "zh-Hans")
	nv, _ := render(t, a, next, "zh-Hans")
	return next, nv
}

func r3Evidence(ref, quote string) entry.Evidence {
	return entry.Evidence{Source: entry.SrcChat, Ref: ref, Day: "2026-12-28", Role: "user", Quote: quote}
}

func r3Direct(ref, quote string) entry.Evidence {
	ev := r3Evidence(ref, quote)
	ev.Who = entry.WhoSelf
	ev.Authority = entry.AuthDirectSelfStatement
	return ev
}

func r3Other(ref, quote, speaker string) entry.Evidence {
	ev := r3Evidence(ref, quote)
	ev.Who = "person:" + speaker
	ev.Speaker = speaker
	ev.Role = "other"
	return ev
}

func r3Automated(ref, quote string) entry.Evidence {
	ev := r3Evidence(ref, quote)
	ev.Who = entry.WhoSelf
	ev.Authority = entry.AuthAutomatedDispatch
	return ev
}

func TestR3RetiredCardEntryOpensAndCorrected(t *testing.T) {
	a := v4App(t)
	seed(a)
	a.c.St.Lock()
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("e-live-%02d", i)
		a.c.St.S.Entries[id] = &entry.Entry{ID: id, Facet: entry.People, Person: "person:lark-u2", Part: entry.PartFact,
			Text: fmt.Sprintf("合成条目 %02d", i), Status: entry.Stable}
	}
	a.c.St.S.Entries["e-retired"] = &entry.Entry{ID: "e-retired", Facet: entry.People, Person: "person:lark-u2", Part: entry.PartFact,
		Text: "已退休但仍可查找的合成条目", Status: entry.Retired,
		Verdicts: []entry.Verdict{{By: "user", Mark: "wrong", Note: "unsupported"}}}
	a.c.St.Unlock()

	s := page{Tab: tabPeople, Open: "card:person:lark-u2", PartFilter: entry.PartFact}
	v, _ := render(t, a, s, "zh-Hans")
	s, v = r3Do(t, a, s, v, "card:next", nil)
	if s.Pos["card"] != 40 {
		t.Fatalf("card pager position = %+v", s.Pos)
	}
	row := findActionComponent(v, "open:e-retired")
	if row == nil {
		t.Fatal("retired entry is not reachable on the card's second page")
	}
	if row.Badge == nil || row.Badge.Text != "判了不对" {
		t.Fatalf("retired row badge = %+v", row.Badge)
	}
	s, v = r3Push(t, a, v, "open:e-retired")
	seg := findActionComponent(v, "mark")
	if seg == nil || seg.Name != "m:e-retired" || seg.Value != "unsupported" {
		t.Fatalf("unsupported verdict control = %+v", seg)
	}
	hasUnsupported := false
	for _, choice := range seg.Choices {
		hasUnsupported = hasUnsupported || choice.Value == "unsupported"
	}
	if !hasUnsupported {
		t.Fatal("current unsupported value is missing from the choices")
	}
	_, _ = r3Do(t, a, s, v, "mark", map[string]string{"m:e-retired": "right"})
	if got := lastMark(a.c.St.S.Entries["e-retired"].Verdicts); got != "right" {
		t.Fatalf("verdict after correction = %q", got)
	}
}

func TestR3WrongReportedAndOverdueKeepWrongBadge(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.Entries["e-reported-wrong"] = &entry.Entry{ID: "e-reported-wrong", Facet: entry.People, Person: "person:lark-u2",
		Part: entry.PartInferred, ReportedOnly: true, Text: "合成转述", Status: entry.Candidate,
		Verdicts: []entry.Verdict{{By: "user", Mark: "wrong"}}, Evidence: []entry.Evidence{r3Other("chats/r3-report", "合成转述", "乙")}}
	a.c.St.S.Entries["e-overdue-wrong"] = &entry.Entry{ID: "e-overdue-wrong", Facet: entry.People, Person: "person:lark-u2",
		Part: entry.PartCommitment, Text: "合成逾期承诺", Status: entry.Stable, Flags: []string{"possibly_overdue"},
		Commitment: &entry.Commitment{From: entry.WhoSelf, To: "person:lark-u2", What: "合成事项", Due: "2026-11-01"},
		Verdicts:   []entry.Verdict{{By: "user", Mark: "wrong", Note: "unsupported"}}}
	a.c.St.Unlock()
	s := page{Tab: tabPeople, Open: "card:person:lark-u2"}
	v, _ := render(t, a, s, "zh-Hans")
	peopleRaw := func() string {
		_, raw := render(t, a, page{Tab: tabPeople}, "zh-Hans")
		return raw
	}()
	if !strings.Contains(peopleRaw, "只在人物关系的私人通道里用，按场景隔离，不会出现在对外草稿、派活或锁屏") {
		t.Fatal("people privacy wording was not updated")
	}
	for _, id := range []string{"e-reported-wrong", "e-overdue-wrong"} {
		row := findActionComponent(v, "open:"+id)
		if row == nil || row.Badge == nil || row.Badge.Text != "判了不对" {
			t.Fatalf("%s badge = %+v", id, row)
		}
		if id == "e-reported-wrong" && (!strings.Contains(row.Subtitle, "转述") || strings.Contains(row.Subtitle, "消息来源 ·  2026")) {
			t.Fatalf("reported attribution missing or malformed: %q", row.Subtitle)
		}
		if id == "e-overdue-wrong" && strings.Contains(row.Subtitle, "可能逾期") {
			t.Fatalf("wrong overdue promise must not add another overdue warning: %q", row.Subtitle)
		}
	}
}

func TestR3PortraitQuotesResolveAllEvidenceFromClick(t *testing.T) {
	a := v4App(t)
	entryID := "e-portrait-quotes"
	initial := []entry.Evidence{
		r3Direct("chats/r3-a", "同一句话之一：本人"),
		r3Other("chats/r3-a", "同一句话之二：别人", "甲"),
		r3Automated("chats/r3-a", "同一句话之三：自动"),
		r3Direct("agents/machine-a/conflict", "同句冲突"),
		r3Automated("agents/machine-a/conflict", "同句冲突"),
		r3Direct("chats/r3-d", "生成后另一个出处出现同句"),
		r3Direct("", "没有编号的本人原话"),
		r3Direct("chats/r3-other-ref", "没有编号但不得借别的出处"),
		r3Automated("chats/r3-e", "自动派发原话"),
	}
	a.c.St.Lock()
	a.c.St.S.Entries[entryID] = &entry.Entry{ID: entryID, Facet: entry.Persona, Text: "合成画像线索", Evidence: initial}
	a.c.St.Unlock()

	quotes := []portrait.PortraitQuote{
		{Ref: "chats/r3-a", Text: "同一句话之一：本人"},
		{Ref: "chats/r3-a", Text: "同一句话之二：别人"},
		{Ref: "chats/r3-a", Text: "同一句话之三：自动"},
		{Ref: "agents/machine-a/conflict", Text: "同句冲突"},
		{Ref: "chats/r3-c", Text: "生成后才到的同句新证据"},
		{Ref: "chats/r3-d", Text: "生成后另一个出处出现同句"},
		{Ref: "", Text: "没有编号的本人原话"},
		{Ref: "", Text: "没有编号但不得借别的出处"},
		{Ref: "chats/r3-e", Text: "自动派发原话"},
		{Ref: "agents/machine-a/ordinary-cold", Text: "只剩冷层摘要的普通会话"},
		{Ref: "agents/machine-a/auto-cold", Text: "只剩冷层摘要的自动会话"},
		{Ref: "", Text: "只剩冷层摘要且没有编号"},
	}
	pt := portrait.New("zh-Hans")
	sec, ok := pt.Section(entry.PortraitDimThinkingDecision)
	if !ok {
		t.Fatal("missing synthetic portrait section")
	}
	sec.Claims = []portrait.PortraitClaim{{ID: "pt-r3-quotes", Dimension: entry.PortraitDimThinkingDecision,
		Text: "合成画像原话核查", Status: entry.PortraitStatusProposed, SourceKind: portrait.SourceMultiScene,
		EvidenceIDs: []string{entryID}, Quotes: quotes}}
	pt.Normalize()
	a.setPortraitLocal(pt)

	// These arrive after the portrait claim and its quotes were generated.
	a.c.St.Lock()
	e := a.c.St.S.Entries[entryID]
	e.Evidence = append(e.Evidence, r3Automated("chats/r3-c", "生成后才到的同句新证据"))
	e.Evidence = append(e.Evidence, r3Automated("chats/r3-d-new", "生成后另一个出处出现同句"))
	if a.c.St.S.SeenSessions == nil {
		a.c.St.S.SeenSessions = map[string]*store.SeenSession{}
	}
	a.c.St.S.SeenSessions["machine-a/auto-cold"] = &store.SeenSession{ByPersona: true, SessionClass: entry.SessionDispatchedTask}
	a.c.St.Unlock()

	s := page{Tab: tabStart, Open: "pt:pt-r3-quotes"}
	v, raw := render(t, a, s, "zh-Hans")
	items := viewItems(v)
	got := map[string]string{}
	links := map[string]string{}
	for i, it := range items {
		if !strings.HasPrefix(it.Text, "「") || !strings.HasSuffix(it.Text, "」") || i+1 >= len(items) {
			continue
		}
		quote := strings.TrimSuffix(strings.TrimPrefix(it.Text, "「"), "」")
		got[quote] = items[i+1].Text
		if i+2 < len(items) && items[i+2].Action != nil {
			links[quote] = items[i+2].Action.Open
		}
	}
	want := map[string]string{
		"同一句话之一：本人":    "你",
		"同一句话之二：别人":    "甲",
		"同一句话之三：自动":    "自动派发，不是你说的",
		"同句冲突":         "来源待核",
		"生成后才到的同句新证据":  "自动派发，不是你说的",
		"生成后另一个出处出现同句": "你",
		"没有编号的本人原话":    "你",
		"没有编号但不得借别的出处": "来源待核",
		"自动派发原话":       "自动派发，不是你说的",
		"只剩冷层摘要的普通会话":  "来源待核",
		"只剩冷层摘要的自动会话":  "自动派发，不是你说的",
		"只剩冷层摘要且没有编号":  "来源待核",
	}
	for quote, speaker := range want {
		if !strings.Contains(got[quote], speaker) {
			t.Errorf("quote %q meta = %q, want speaker %q", quote, got[quote], speaker)
		}
	}
	for quote, target := range map[string]string{
		"只剩冷层摘要的普通会话": "persona://session/machine-a/ordinary-cold",
		"只剩冷层摘要的自动会话": "persona://session/machine-a/auto-cold",
		"同句冲突":        "persona://session/machine-a/conflict",
	} {
		if links[quote] != target {
			t.Errorf("quote %q link = %q, want %q", quote, links[quote], target)
		}
	}
	if links["只剩冷层摘要且没有编号"] != "" {
		t.Fatalf("quote without ref emitted link %q", links["只剩冷层摘要且没有编号"])
	}
	for _, internal := range []string{"chats/", "agents/"} {
		if strings.Contains(raw, internal) {
			t.Fatalf("portrait page leaked internal ref prefix %s", internal)
		}
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func r3PushOpen(t *testing.T, a *app, v *wire.View, open string) (page, *wire.View, bool) {
	t.Helper()
	for _, it := range viewItems(v) {
		if it.Action == nil || it.Action.Push == nil {
			continue
		}
		var p page
		if json.Unmarshal([]byte(it.Action.Push.State), &p) == nil && p.Open == open {
			nv, _ := render(t, a, p, "zh-Hans")
			return p, nv, true
		}
	}
	return page{}, nil, false
}

func TestR3FacetEvidenceRelatedBackChainFromClick(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	for i := 0; i < 41; i++ {
		id := fmt.Sprintf("e-nav-%02d", i)
		e := &entry.Entry{ID: id, Facet: entry.Workflow, Text: "导航检索词 合成条目 " + id, Status: entry.Stable}
		if i == 40 {
			for j := 0; j < 45; j++ {
				e.Evidence = append(e.Evidence, r3Direct("chats/r3-nav", fmt.Sprintf("合成出处 %02d", j)))
			}
			e.Members = []string{"e-related"}
		}
		a.c.St.S.Entries[id] = e
	}
	a.c.St.S.Entries["e-related"] = &entry.Entry{ID: "e-related", Facet: entry.Workflow, Text: "相关的下一层合成条目", Status: entry.Stable}
	a.c.St.Unlock()

	s := page{Tab: tabFacets, Facet: string(entry.Workflow)}
	v, _ := render(t, a, s, "zh-Hans")
	s, v = r3Do(t, a, s, v, "entry:search", map[string]string{"q": "导航检索词"})
	s, v = r3Do(t, a, s, v, "facet:next", nil)
	if s.Query != "导航检索词" || s.Pos["facet"] != 40 {
		t.Fatalf("facet second-page search state = %+v", s)
	}
	s, v = r3Push(t, a, v, "open:e-nav-40")
	s, v = r3Do(t, a, s, v, "evidence:next", nil)
	if s.Pos["evidence"] != 20 {
		t.Fatalf("evidence position = %+v", s.Pos)
	}
	if findActionComponent(v, "open:e-related") == nil {
		t.Fatal("related entry missing from evidence-second-page detail")
	}
	related, rv := r3Push(t, a, v, "open:e-related")
	if related.From == nil || related.From.Open != "e:e-nav-40" || related.From.Pos["evidence"] != 20 {
		t.Fatalf("related page did not preserve full parent state: %+v", related)
	}
	back, bv := r3Do(t, a, related, rv, "back", nil)
	if back.Open != "e:e-nav-40" || back.Pos["evidence"] != 20 || back.Query != "" {
		t.Fatalf("back from related = %+v", back)
	}
	back, bv = r3Do(t, a, back, bv, "back", nil)
	if back.Open != "" || back.Query != "导航检索词" || back.Pos["facet"] != 40 {
		t.Fatalf("back to facet list = %+v", back)
	}
}

func TestR3PeopleCardFilterSearchBackChainFromClick(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	for i := 0; i < 40; i++ {
		who := fmt.Sprintf("person:r3-%02d", i)
		a.c.St.S.Contacts[who] = &entry.Contact{Person: who, Name: fmt.Sprintf("合成导航人物 %02d", i), Score: 100 + i, Last: "2026-12-28", Ties: map[string]int{"dm": 1}}
	}
	who := "person:r3-target"
	a.c.St.S.Contacts[who] = &entry.Contact{Person: who, Name: "合成导航人物 目标", Score: 1, Last: "2026-12-28", Ties: map[string]int{"dm": 1}}
	for i := 0; i < 41; i++ {
		id := fmt.Sprintf("e-person-nav-%02d", i)
		a.c.St.S.Entries[id] = &entry.Entry{ID: id, Facet: entry.People, Person: who, Part: entry.PartFact,
			Text: fmt.Sprintf("合成导航条目 %02d", i), Status: entry.Stable}
	}
	a.c.St.Unlock()

	s := page{Tab: tabPeople}
	v, _ := render(t, a, s, "zh-Hans")
	s, v = r3Do(t, a, s, v, v.Search.Action.ID, map[string]string{"q": "合成导航人物"})
	s, v = r3Do(t, a, s, v, "people:next", nil)
	if s.Pos["people"] != 40 {
		t.Fatalf("people position = %+v", s.Pos)
	}
	s, v, ok := r3PushOpen(t, a, v, "card:"+who)
	if !ok {
		t.Fatal("target person card not found on second people page")
	}
	s, v = r3Do(t, a, s, v, "card:search", map[string]string{"q": "合成导航条目"})
	s, v = r3Do(t, a, s, v, "card:filter", map[string]string{"part": entry.PartFact})
	s, v = r3Do(t, a, s, v, "card:next", nil)
	if s.Query != "合成导航条目" || s.PartFilter != entry.PartFact || s.Pos["card"] != 40 {
		t.Fatalf("card second-page state = %+v", s)
	}
	s, v = r3Push(t, a, v, "open:e-person-nav-40")
	back, bv := r3Do(t, a, s, v, "back", nil)
	if back.Open != "card:"+who || back.Query != "合成导航条目" || back.PartFilter != entry.PartFact || back.Pos["card"] != 40 {
		t.Fatalf("back to card = %+v", back)
	}
	back, _ = r3Do(t, a, back, bv, "back", nil)
	if back.Open != "" || back.Query != "合成导航人物" || back.Pos["people"] != 40 {
		t.Fatalf("back to people list = %+v", back)
	}
}

func TestR3TenPushesDropOnlyEarliestLayer(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("e-depth-%02d", i)
		e := &entry.Entry{ID: id, Facet: entry.Workflow, Text: "合成层级 " + id, Status: entry.Stable}
		if i < 9 {
			e.Members = []string{fmt.Sprintf("e-depth-%02d", i+1)}
		}
		a.c.St.S.Entries[id] = e
	}
	a.c.St.Unlock()
	s := page{Tab: tabFacets, Facet: string(entry.Workflow)}
	v, _ := render(t, a, s, "zh-Hans")
	s, v = r3Push(t, a, v, "open:e-depth-00")
	for i := 1; i < 10; i++ {
		action := fmt.Sprintf("open:e-depth-%02d", i)
		if findActionComponent(v, action) == nil {
			t.Fatalf("depth entry %d missing", i)
		}
		s, v = r3Push(t, a, v, action)
	}
	if s.Open != "e:e-depth-09" {
		t.Fatalf("final open = %q", s.Open)
	}
	var chain []string
	for p := s.From; p != nil; p = p.From {
		chain = append(chain, p.Open)
	}
	want := []string{"e:e-depth-08", "e:e-depth-07", "e:e-depth-06", "e:e-depth-05", "e:e-depth-04", "e:e-depth-03", "e:e-depth-02"}
	if fmt.Sprint(chain) != fmt.Sprint(want) {
		t.Fatalf("retained chain = %v, want %v", chain, want)
	}
	bv := v
	for i := 0; i < 7; i++ {
		s, bv = r3Do(t, a, s, bv, "back", nil)
	}
	if s.Open != "e:e-depth-02" || s.From != nil {
		t.Fatalf("earliest retained page after seven backs = %+v", s)
	}
}

func TestR3SplitReturnsToSearchedFilteredPeopleList(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.PersonMerges = []entry.PersonMerge{{ID: "pm-r3", Persons: []string{"person:lark-u2", "person:lark-u3"}}}
	a.c.St.Unlock()
	s := page{Tab: tabPeople, Open: "card:person:lark-u2", Query: "卡片内搜索", PartFilter: entry.PartFact,
		From: &page{Tab: tabPeople, Query: "人物列表搜索", Pos: map[string]int{"people": 40}}}
	v, _ := render(t, a, s, "zh-Hans")
	next, _ := r3Do(t, a, s, v, "people:split:pm-r3", nil)
	if next.Open != "" || next.Query != "人物列表搜索" || next.Pos["people"] != 40 || next.From != nil {
		t.Fatalf("split did not pop original people list: %+v", next)
	}

	s = page{Tab: tabPeople, Open: "card:person:lark-u2", Query: "卡片内搜索", PartFilter: entry.PartFact}
	v, _ = render(t, a, s, "zh-Hans")
	next, _ = r3Do(t, a, s, v, "people:split:pm-r3", nil)
	if next.Tab != tabPeople || next.Open != "" || next.Query != "" || next.PartFilter != "" || len(next.Pos) != 0 {
		t.Fatalf("split without parent did not return to clean people list: %+v", next)
	}
}

func TestR3EveryBrowsingHandlerAndPagerSkipsPublishUnderLock(t *testing.T) {
	a := v4App(t)
	seed(a)
	a.c.St.Lock()
	a.c.St.S.Entries["e-registry"] = &entry.Entry{ID: "e-registry", Facet: entry.Workflow, Text: "合成浏览登记",
		Evidence: []entry.Evidence{r3Direct("chats/r3-registry", "合成出处")}, Members: []string{"e-related-registry"}}
	a.c.St.S.Entries["e-related-registry"] = &entry.Entry{ID: "e-related-registry", Facet: entry.Workflow, Text: "合成下一层"}
	a.c.Publish()
	a.c.St.Unlock()

	valuesFor := func(action string) (page, map[string]string) {
		switch action {
		case "facet":
			return page{Tab: tabFacets}, map[string]string{"facet": string(entry.Workflow)}
		case "facet:chart":
			return page{Tab: tabFacets}, map[string]string{"chart_mode": "count"}
		case "check":
			return page{Tab: tabCheck}, map[string]string{"check": "u1"}
		case "people:search":
			return page{Tab: tabPeople}, map[string]string{"q": "synthetic"}
		case "card:search", "card:filter":
			return page{Tab: tabPeople, Open: "card:person:lark-u2"}, map[string]string{"q": "synthetic", "part": entry.PartFact}
		case "entry:search":
			return page{Tab: tabFacets, Facet: string(entry.Workflow)}, map[string]string{"q": "synthetic"}
		default:
			return page{Tab: tabFacets}, nil
		}
	}
	assertNoPublish := func(t *testing.T, s page, action string, values map[string]string) {
		t.Helper()
		a.c.St.Lock()
		defer a.c.St.Unlock()
		beforeSnapshot := a.c.Live.Snapshot()
		beforeGen := a.memCacheGeneration()
		beforeSaves := a.c.St.StateSaveCount()
		res, err := a.homeAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			State: ext.EncodeState(s), Action: action, Values: values, Locale: "zh-Hans", UIVersion: 6,
		}})
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		if res.View != nil {
			if err := wire.CheckView(res.View); err != nil {
				t.Fatalf("%s: %v", action, err)
			}
		}
		if got := a.c.Live.Snapshot(); got != beforeSnapshot {
			t.Fatalf("%s published a new snapshot while lock was held", action)
		}
		if got := a.memCacheGeneration(); got != beforeGen {
			t.Fatalf("%s changed cache generation %d -> %d", action, beforeGen, got)
		}
		if got := a.c.St.StateSaveCount(); got != beforeSaves {
			t.Fatalf("%s saved state %d -> %d", action, beforeSaves, got)
		}
	}

	for action := range browsingActions {
		s, values := valuesFor(action)
		t.Run("handler/"+action, func(t *testing.T) { assertNoPublish(t, s, action, values) })
	}
	for scope := range browsingPageSizes {
		s := page{Tab: tabFacets, Facet: string(entry.Workflow)}
		switch scope {
		case "people", "people-focus":
			s = page{Tab: tabPeople}
		case "card":
			s = page{Tab: tabPeople, Open: "card:person:lark-u2"}
		case "evidence", "related-counters", "related-members":
			s = page{Tab: tabFacets, Facet: string(entry.Workflow), Open: "e:e-registry"}
		}
		t.Run("pager/"+scope, func(t *testing.T) {
			assertNoPublish(t, s, scope+":next", map[string]string{"to": "40"})
		})
	}
}

func TestR3PagerDuringColdTierRebuildRace(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "")
	restore := store.SetColdTierMinEntriesForTest(20)
	defer restore()
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.ActiveDays = []string{"2026-11-01", "2026-12-10"}
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("e-cold-race-%03d", i)
		a.c.St.S.Entries[id] = &entry.Entry{ID: id, Facet: entry.Workflow, Grain: entry.Action,
			Text: fmt.Sprintf("合成冷层条目 %d", i), Status: entry.Dormant, Origin: entry.Behavior,
			First: "2026-10-01", Last: "2026-10-15", Count: 1,
			Evidence: []entry.Evidence{r3Direct("chats/r3-cold", "合成冷层原话")}}
	}
	a.c.Publish()
	a.c.St.Unlock()

	start := make(chan struct{})
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 4; i++ {
			if err := a.c.St.Retier("2026-12-10"); err != nil {
				errs <- fmt.Errorf("retier %d: %w", i, err)
				return
			}
		}
	}()
	for reader := 0; reader < 3; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s := page{Tab: tabFacets, Facet: string(entry.Workflow), Query: "合成冷层"}
			for i := 0; i < 12; i++ {
				res, err := a.homeAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					State: ext.EncodeState(s), Action: "facet:next", Values: map[string]string{"to": fmt.Sprint((i % 2) * 40)},
					Locale: "zh-Hans", UIVersion: 6,
				}})
				if err != nil {
					errs <- fmt.Errorf("pager: %w", err)
					return
				}
				if res.View == nil {
					errs <- fmt.Errorf("missing pager view")
					return
				}
				if err := wire.CheckView(res.View); err != nil {
					errs <- err
					return
				}
				if err := json.Unmarshal([]byte(res.View.State), &s); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestR3SearchResetFromExistingPage(t *testing.T) {
	a := v4App(t)
	s := page{Tab: tabFacets, Facet: string(entry.Workflow), Query: "old", Pos: map[string]int{"facet": 40, "evidence": 20}}
	_, next := act(t, a, s, "entry:search", map[string]string{"q": "new"}, "zh-Hans")
	if next.Query != "new" || len(next.Pos) != 0 {
		t.Fatalf("search retained old pager state: %+v", next)
	}
}

func TestR3RunningStatusUsesLiveAppState(t *testing.T) {
	a := v4App(t)
	a.c.Cfg.DailyAt = "03:30"
	a.running = "daily-synthetic"
	if got := a.curationStatus(tr{}, a.c.St.S); !strings.Contains(got, "正在整理") {
		t.Fatalf("running status = %q", got)
	}
}

func TestR3KnownFieldLabelRenderedFromClick(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.Entries["e-field-label"] = &entry.Entry{ID: "e-field-label", Facet: entry.World, Type: "collaborates_with",
		Text: "合成关系字段", Status: entry.Stable}
	a.c.St.Unlock()
	v, _ := render(t, a, page{Tab: tabFacets, Facet: string(entry.World)}, "zh-Hans")
	row := findActionComponent(v, "open:e-field-label")
	if row == nil || !strings.Contains(row.Subtitle, "合作") || strings.Contains(row.Subtitle, "collaborates_with") {
		t.Fatalf("field label row = %+v", row)
	}
}

func TestR3LongEvidenceQuoteKeeps1900Limit(t *testing.T) {
	a := v4App(t)
	long := strings.Repeat("合", 1500)
	a.c.St.Lock()
	a.c.St.S.Entries["e-long-quote"] = &entry.Entry{ID: "e-long-quote", Facet: entry.Interaction, Text: "合成超长原话",
		Status: entry.Stable, Evidence: []entry.Evidence{r3Direct("chats/r3-long", long)}}
	a.c.St.Unlock()
	v, _ := render(t, a, page{Tab: tabFacets, Facet: string(entry.Interaction), Open: "e:e-long-quote"}, "zh-Hans")
	found := false
	for _, it := range viewItems(v) {
		if strings.Contains(it.Text, long) {
			found = true
		}
	}
	if !found {
		t.Fatal("1500-rune quote was clipped to the old 120-rune limit")
	}
}

func TestR3ColdTotalShownOnlyWithoutSearch(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "")
	restore := store.SetColdTierMinEntriesForTest(20)
	defer restore()
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.ActiveDays = []string{"2026-11-01", "2026-12-10"}
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("e-cold-total-%03d", i)
		a.c.St.S.Entries[id] = &entry.Entry{ID: id, Facet: entry.Workflow, Grain: entry.Action,
			Text: fmt.Sprintf("合成冷层总数 %d", i), Status: entry.Dormant, Origin: entry.Behavior,
			First: "2026-10-01", Last: "2026-10-15", Count: 1}
	}
	a.c.St.Unlock()
	if err := a.c.St.Retier("2026-12-10"); err != nil {
		t.Fatal(err)
	}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()

	v, raw := render(t, a, page{Tab: tabFacets, Facet: string(entry.Workflow)}, "zh-Hans")
	st, done := a.read()
	cold := st.ColdPageable()
	done()
	if cold == 0 {
		t.Fatal("cold fixture has no pageable cold entries")
	}
	want := fmt.Sprintf("所有分类合计另有 %d 条", cold)
	if !strings.Contains(string(raw), want) {
		t.Fatalf("cold total %q missing from facet page", want)
	}
	_, searched := render(t, a, page{Tab: tabFacets, Facet: string(entry.Workflow), Query: "合成"}, "zh-Hans")
	if strings.Contains(searched, "所有分类合计另有") {
		t.Fatal("search page must not show the all-category cold total")
	}
	_ = v
}
