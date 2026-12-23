package main

import (
	"fmt"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func checkVisualView(t *testing.T, v *wire.View) {
	t.Helper()
	checkJournalNodes(t, v)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw := encode(v)
	if err := wire.CheckViewJSON(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := wire.DecodeCheckedStreamViewJSON(raw); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayVisualMarkdown(t *testing.T) {
	text := "* _ # [ ] ( ) < > ` ~ \\ ![图](http://example.invalid) <mailto:a@example.invalid> www.example.invalid &lt;"
	safe := escapeMarkdownInline(text)
	if html.UnescapeString(safe) != text || strings.ContainsAny(safe, "*_[()]<>`~\\:@.") || strings.Contains(escapeMarkdownInline("标题\n> 引用"), "\n") {
		t.Fatal(safe)
	}
	s, hub, _ := rdDigestEnv(t)
	g := segment{Key: hashID("visual"), Scene: "meeting", To: 60000}
	fact := recordDisplayV2Fact{text: text, evidence: []recordDisplayV2Evidence{{quote: text}}}
	p := recordDisplayV2Prepared{title: "会议", summary: &fact, decisions: []recordDisplayV2Fact{fact}, followups: []recordDisplayV2Fact{fact}, location: &recordDisplayV2Fact{text: "展厅"}, source: &recordDisplayV2Fact{text: "现场记录"}}
	for _, platform := range rdJournalPlatforms {
		v := &wire.View{}
		st := readerState{Key: g.Key, Day: "2026-01-01"}
		s.episodeHeader(v, g, time.UTC, st, "", p)
		gatewaySummaryStream(v, g, p, time.UTC, &st)
		fitJournal(v, platform)
		checkVisualView(t, v)
		checkVisualLayout(t, v, platform)
		if len(v.Sections[0].Items[0].Facts) != 5 || v.Sections[1].Items[0].Text != "**"+safe+"**" || !strings.HasSuffix(v.Sections[2].Items[1].Text, safe) || v.Sections[3].Items[0].Text != safe {
			t.Fatal("unsafe markdown or missing facts")
		}
	}
	if hub.callCount() != 0 {
		t.Fatal("model called")
	}
}
func checkVisualLayout(t *testing.T, v *wire.View, platform string) {
	t.Helper()
	wide := platform == "web" || platform == "mac"
	if wide && v.Layout != wire.LayoutSplit || !wide && v.Layout != wire.LayoutStack {
		t.Fatal(platform, v.Layout)
	}
	for _, sec := range v.Sections {
		if !wide && sec.Pane != "" {
			t.Fatal("stack pane")
		}
		if wide {
			want := wire.PaneMain
			switch sec.Key {
			case "overview-day", "episode", "decisions", "followups", "raw-link", "manage", "unorganized":
				want = wire.PaneSide
			}
			if sec.Pane != want {
				t.Fatal(sec.Key, sec.Pane)
			}
		}
		if platform != "android" {
			continue
		}
		if sec.Icon+sec.IconColor != "" {
			t.Fatal(sec.Key)
		}
		for _, c := range sec.Items {
			if c.Icon+c.IconColor != "" || c.Badge != nil && c.Badge.Color != "" {
				t.Fatal(c.Key)
			}
			for _, b := range c.Badges {
				if b.Color != "" {
					t.Fatal(c.Key)
				}
			}
			for _, tile := range c.Tiles {
				if tile.Color+tile.Icon != "" || tile.Badge != nil && tile.Badge.Color != "" {
					t.Fatal(tile.Key)
				}
			}
		}
	}
}
func TestGatewayVisualDay(t *testing.T) {
	var entries []gatewayEntry
	fact := recordDisplayV2Fact{text: "核对场地。"}
	for i, h := range []int{8, 9, 10, 12, 14, 18} {
		at := int64(h * 3600000)
		g := segment{Key: hashID(fmt.Sprint(i)), Scene: "unknown", From: at, To: at + int64([]int{0, 5, 30, 1, 4, 4}[i])*60000}
		p := recordDisplayV2Prepared{title: fmt.Sprintf("记录%d", i), summary: &fact}
		switch i {
		case 1:
			p.title = "接口测试"
		case 3:
			p.decisions = []recordDisplayV2Fact{fact}
			p.followups = []recordDisplayV2Fact{fact}
		case 4:
			g.Lines = make([]line, 150)
			for range 5 {
				p.chapters = append(p.chapters, recordDisplayV2ChapterOut{title: "地铁路线"})
			}
		case 5:
			g.Lines = make([]line, 30)
		}
		e := gatewayEntry{g, p}
		if e.level() != []gatewayLevel{brief, standard, focus, focus, focus, standard}[i] {
			t.Fatal(i)
		}
		entries = append(entries, e)
	}
	for _, platform := range rdJournalPlatforms {
		v := &wire.View{Title: "智记"}
		gatewayDayPage(v, entries, nil, time.UTC, &readerState{}, "今天", "1970-01-01")
		fitJournal(v, platform)
		checkVisualView(t, v)
		checkVisualLayout(t, v, platform)
		overview := v.Sections[0].Items
		if len(overview[0].Badges) != 4 || len(overview[1].Stats) != 4 || overview[1].Stats[1].Value != "3 场" || overview[2].Kind != wire.ChartKindBar || len(overview[2].Series[0].Points) != 6 || overview[2].Series[0].Points[0].Value != 1 {
			t.Fatal(platform, "overview")
		}
		review := v.Sections[1]
		grid := v.Sections[2].Items[0]
		if len(review.Items) != 2 || review.Footer != gatewayFollowupBoundary || review.Items[0].Badge.Tone != wire.ToneCaution || review.Items[1].Badge.Tone != wire.TonePositive || grid.MaxColumns != 2 || len(grid.Tiles) != 4 || !grid.Tiles[0].Active || grid.Tiles[0].Action.Push.State != review.Items[0].Action.Push.State || grid.Tiles[0].Title != "记录3" {
			t.Fatal(platform, "highlights")
		}
		for i, name := range []string{"清晨", "上午", "午间", "下午", "晚间"} {
			if !strings.HasPrefix(v.Sections[3+i].Title, name) {
				t.Fatal(name)
			}
		}
		morning := v.Sections[4].Items
		if len(v.Sections[3].Items) != 1 || v.Sections[3].Items[0].Badge != nil || morning[1].Style != "secondary" || morning[2].Type != wire.ComponentDivider || morning[4].Type != wire.ComponentMarkdown || !strings.HasSuffix(v.Sections[6].Items[2].Text, "+1 章") {
			t.Fatal("tier presentation")
		}
		if platform != "android" && (morning[0].Icon != "code" || v.Sections[6].Items[0].Icon != "car") {
			t.Fatal("topic icons")
		}
	}
	if len(gatewayOverview(entries[:2], time.UTC, "").Items) != 2 || len(gatewayOverview([]gatewayEntry{entries[0], entries[0], entries[0]}, time.UTC, "").Items) != 2 {
		t.Fatal("redundant chart")
	}
}
func TestGatewayVisualPrompt(t *testing.T) {
	for _, phrase := range []string{"最有价值的实质主题", "不得让广播噪音抢占标题首位", "除非整段仅有广播噪音", "summary.text 和每章 summary", "这段转写是围绕", "转写围绕", "转写主要围绕", "转写内容较零散", "说话人未知，不做身份归因，不编造结论或待办"} {
		if !strings.Contains(recordModelOutputRules, phrase) {
			t.Error(phrase)
		}
	}
}

func TestGatewayVisualPolishRowsAndLayout(t *testing.T) {
	z := zoneOf("Asia/Shanghai")
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, z)
	at := func(h, m int) int64 {
		return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).UnixMilli()
	}
	fact := func(s string) *recordDisplayV2Fact { return &recordDisplayV2Fact{text: s} }
	regular := recordDisplayV2Prepared{title: "常规讨论", summary: fact("沟通日常安排。"),
		chapters: []recordDisplayV2ChapterOut{{title: "广播"}, {title: "全部"}}}
	shortEntry := recordDisplayV2Prepared{title: "短片段", summary: fact("短要点。")}
	longEntry := recordDisplayV2Prepared{title: "长句片段", summary: fact("上午核对了场地。下午检查了灯光。更正，活动已取消。")}
	deepEntry := recordDisplayV2Prepared{title: "架构讨论", summary: fact("梳理服务接口与部署。"),
		chapters: []recordDisplayV2ChapterOut{{title: "广播"}, {title: "报站信息"}, {title: "提示"}, {title: "接口梳理"}}}
	actionEntry := recordDisplayV2Prepared{title: "方案评审", summary: fact("确认方案。"),
		decisions: []recordDisplayV2Fact{{text: "确定方案。"}},
		followups: []recordDisplayV2Fact{{text: "复核场地。"}},
		chapters:  []recordDisplayV2ChapterOut{{title: "方案确认"}, {title: "后续安排"}}}
	entries := []gatewayEntry{
		{segment{Key: hashID("c"), Scene: "unknown", From: at(9, 0), To: at(9, 10)}, regular},
		{segment{Key: hashID("d"), Scene: "unknown", From: at(9, 11), To: at(9, 13), Lines: make([]line, 2)}, shortEntry},
		{segment{Key: hashID("e"), Scene: "unknown", From: at(9, 14), To: at(9, 16), Lines: make([]line, 3)}, longEntry},
		{segment{Key: hashID("a"), Scene: "meeting", From: at(11, 25), To: at(11, 55), Lines: make([]line, 10)}, deepEntry},
		{segment{Key: hashID("b"), Scene: "meeting", From: at(11, 56), To: at(11, 57), Lines: make([]line, 4)}, actionEntry},
	}
	wantLevels := []gatewayLevel{standard, brief, brief, focus, focus}
	for i, e := range entries {
		if e.level() != wantLevels[i] {
			t.Fatalf("level %d = %v", i, e.level())
		}
	}
	for _, platform := range rdJournalPlatforms {
		t.Run(platform, func(t *testing.T) {
			v := &wire.View{Title: "智记"}
			st := readerState{}
			gatewayDayPage(v, entries, nil, z, &st, "今天", day.Format(time.DateOnly))
			fitJournal(v, platform)
			checkVisualView(t, v)
			checkVisualLayout(t, v, platform)
			overview := v.Sections[0]
			if overview.Key != "overview-day" || overview.Title != "当天速览" {
				t.Fatal("overview title", overview.Title)
			}
			head, stats := overview.Items[0], overview.Items[1]
			if head.Subtitle != "09:00 – 11:57 · UTC+8" || len(head.Badges) != 4 ||
				head.Badges[0].Text != "1 项决定" || head.Badges[1].Text != "1 项后续待核对" || head.Badges[2].Text != "2 场重点" || head.Badges[3].Text != "5 条智记" {
				t.Fatal("header", head.Subtitle, head.Badges)
			}
			if stats.Stats[0].Value != "45 分钟" || stats.Stats[1].Value != "2 场" || stats.Stats[1].Detail != "" ||
				stats.Stats[2].Value != "8 章" || stats.Stats[3].Value != "2 项" || stats.Stats[3].Tone != wire.ToneCaution {
				t.Fatal("stats", stats.Stats)
			}
			review := v.Sections[1]
			wantPane := ""
			if platform == "web" || platform == "mac" {
				wantPane = wire.PaneMain
			}
			if review.Key != "review-day" || v.Sections[2].Key != "highlights" || review.Pane != wantPane {
				t.Fatal("review order or pane", review.Key, review.Pane)
			}
			if platform != "android" && (review.Icon != "bell" || review.IconColor != "amber") {
				t.Fatal("review icon", review.Icon, review.IconColor)
			}
			wantReview := []struct {
				icon, title, badge, sub string
				tone                    string
			}{
				{"bell", "复核场地。", "待核对", "11:56 · 方案评审", wire.ToneCaution},
				{"check", "确定方案。", "决定", "11:56 · 方案评审", wire.TonePositive},
			}
			if len(review.Items) != len(wantReview) {
				t.Fatal("review items", len(review.Items))
			}
			for i, want := range wantReview {
				row := review.Items[i]
				if row.Key != fmt.Sprintf("review-%d", i) || row.Value != "" || row.Title != want.title || row.Subtitle != want.sub || row.Badge == nil || row.Badge.Text != want.badge || row.Badge.Tone != want.tone {
					t.Fatalf("review row %d: %+v", i, row)
				}
				if platform != "android" && row.Icon != want.icon {
					t.Fatalf("review icon %d: %s", i, row.Icon)
				}
			}
			grid := v.Sections[2].Items[0]
			if grid.Type != wire.ComponentGrid || len(grid.Tiles) != 4 {
				t.Fatal("highlights grid")
			}
			wantTiles := []struct {
				title, sub, badge string
				active            bool
			}{
				{"方案评审", "含 1 项决定与 1 项待核对后续 · 2 章", "1 项后续", true},
				{"架构讨论", "4 章 · 接口梳理", "重点", false},
				{"常规讨论", "2 章 · 广播", "", false},
				{"长句片段", "3 条原文", "", false},
			}
			for i, want := range wantTiles {
				tile := grid.Tiles[i]
				if tile.Key != fmt.Sprintf("highlight-%d", i) || tile.Title != want.title || tile.Subtitle != want.sub || tile.Active != want.active {
					t.Fatalf("tile %d: %+v", i, tile)
				}
				if want.badge == "" {
					if tile.Badge != nil {
						t.Fatalf("unexpected tile badge %d", i)
					}
				} else if tile.Badge == nil || tile.Badge.Text != want.badge {
					t.Fatalf("tile badge %d: %+v", i, tile.Badge)
				}
			}
			period := v.Sections[3]
			if period.Title != "上午 · 09:00 – 11:57 · 5 场" || period.Key != timeKey(entries[0].group.Key, 0)+"-period" {
				t.Fatal("period header", period.Title)
			}
			dividers := 0
			for _, item := range period.Items {
				if item.Type == wire.ComponentDivider {
					dividers++
				}
			}
			if dividers != 4 {
				t.Fatal("dividers", dividers)
			}
			wantRows := []struct {
				sub, badge, color string
				hasBadge          bool
			}{
				{"09:00 – 09:10 · 10 分钟 · 2 章 · 0 条原文", "", "", false},
				{"09:11 – 09:13 · 2 分钟 · 短要点。", "", "", false},
				{"09:14 – 09:16 · 2 分钟 · 3 条原文", "", "", false},
				{"11:25 – 11:55 · 30 分钟 · 4 章 · 10 条原文", "重点", wire.ColorBlue, true},
				{"11:56 – 11:57 · 1 分钟 · 2 章 · 4 条原文", "1 项后续", "", true},
			}
			for i, want := range wantRows {
				row := rdButtonByKey(v, timeKey(entries[i].group.Key, i)+"-topic")
				if row == nil || row.Value != "" || row.Title != entries[i].digest.title || row.Subtitle != want.sub || strings.Contains(row.Subtitle, "内容较长") {
					t.Fatalf("timeline row %d: %+v", i, row)
				}
				if !want.hasBadge {
					if row.Badge != nil {
						t.Fatalf("unexpected row badge %d: %+v", i, row.Badge)
					}
					continue
				}
				if row.Badge == nil || row.Badge.Text != want.badge || platform != "android" && row.Badge.Color != want.color {
					t.Fatalf("row badge %d: %+v", i, row.Badge)
				}
			}
		})
	}
	for _, tc := range []struct {
		ms   int64
		want string
	}{
		{0, "瞬间"},
		{(30 * time.Second).Milliseconds(), "30 秒"},
		{(44 * time.Minute).Milliseconds(), "44 分钟"},
		{time.Hour.Milliseconds(), "1 小时"},
		{(5 * time.Hour).Milliseconds(), "5 小时"},
		{(5*time.Hour + 30*time.Second).Milliseconds(), "5 小时"},
		{(5*time.Hour + 20*time.Minute).Milliseconds(), "5h 20m"},
	} {
		if got := compactDuration(tc.ms); got != tc.want {
			t.Errorf("compactDuration(%d) = %q, want %q", tc.ms, got, tc.want)
		}
	}
	longEntries := []gatewayEntry{
		{segment{Key: hashID("h1"), Scene: "unknown", From: at(9, 0), To: at(14, 0)}, recordDisplayV2Prepared{title: "长会", summary: fact("很长。")}},
		{segment{Key: hashID("h2"), Scene: "unknown", From: at(14, 20), To: at(14, 40)}, recordDisplayV2Prepared{title: "短会", summary: fact("很短。")}},
	}
	ov := gatewayOverview(longEntries, z, "今天")
	if ov.Title != "当天速览" || ov.Items[0].Subtitle != "09:00 – 14:40 · UTC+8" || ov.Items[1].Stats[0].Value != "5h 20m" || ov.Items[1].Stats[1].Detail != "" {
		t.Fatal("compact overview", ov.Items[0].Subtitle, ov.Items[1].Stats)
	}
}

func TestGatewayVisualFocusAndHighlightsRanking(t *testing.T) {
	fallback := recordDigestFallbackSummaryAroundPrefix + "主题" + recordDigestFallbackSummaryAroundSuffix
	singleFallback := recordDigestFallbackSummarySinglePrefix + "主题" + recordDigestFallbackSummarySingleSuffix
	neutralFallback := recordDigestFallbackNeutralSummary
	local := recordDisplayV2Prepared{title: "本地整理", summary: &recordDisplayV2Fact{text: fallback}}
	if !isLocalFallbackDigest(local) || isLocalFallbackDigest(recordDisplayV2Prepared{summary: &recordDisplayV2Fact{text: "直接摘要。"}}) || isLocalFallbackDigest(recordDisplayV2Prepared{}) {
		t.Fatal("local fallback detection")
	}
	for _, text := range []string{fallback, singleFallback, neutralFallback} {
		if !isLocalFallbackDigest(recordDisplayV2Prepared{summary: &recordDisplayV2Fact{text: text}}) {
			t.Fatalf("local fallback variant missed: %q", text)
		}
	}
	for _, text := range []string{
		"直接摘要。",
		"模型围绕主题展开，已按话题和时间整理，章节内保留对应原文。",
		"记录围绕主题展开，已按话题和时间整理。",
		"记录围绕展开，已按话题和时间整理，章节内保留对应原文。",
		"记录主要围绕展开，章节内保留对应原文。",
		"记录已按时间整理。",
		"记录主要围绕主题展开，已按话题和时间整理，章节内保留对应原文。",
	} {
		if isLocalFallbackDigest(recordDisplayV2Prepared{summary: &recordDisplayV2Fact{text: text}}) {
			t.Fatalf("model summary misclassified as local fallback: %q", text)
		}
	}
	normal := func(title, summary string, chapters ...int) recordDisplayV2Prepared {
		p := recordDisplayV2Prepared{title: title, summary: &recordDisplayV2Fact{text: summary}}
		if len(chapters) > 0 {
			for i := 0; i < chapters[0]; i++ {
				p.chapters = append(p.chapters, recordDisplayV2ChapterOut{title: fmt.Sprintf("章节%d", i+1)})
			}
		}
		return p
	}
	base := int64(1000000)
	mk := func(minutes, lines int, p recordDisplayV2Prepared) gatewayEntry {
		return gatewayEntry{segment{Key: hashID(p.title), From: base, To: base + int64(minutes)*60000, Scene: "unknown", Lines: make([]line, lines)}, p}
	}
	withAction := func(p recordDisplayV2Prepared) recordDisplayV2Prepared {
		p.decisions = []recordDisplayV2Fact{{text: "确定安排。"}}
		return p
	}
	for _, tc := range []struct {
		name  string
		entry gatewayEntry
		want  gatewayLevel
	}{
		{"30 min", mk(30, 10, normal("a", "直接摘要。")), focus},
		{"29 min", mk(29, 10, normal("b", "直接摘要。")), standard},
		{"5 chapters 150 lines", mk(10, 150, normal("c", "直接摘要。", 5)), focus},
		{"4 chapters 150 lines", mk(10, 150, normal("d", "直接摘要。", 4)), standard},
		{"5 chapters 149 lines", mk(10, 149, normal("e", "直接摘要。", 5)), standard},
		{"local fallback long", mk(60, 200, normal("f", fallback, 6)), standard},
		{"local fallback single long", mk(60, 200, normal("f2", singleFallback, 6)), standard},
		{"local fallback neutral long", mk(60, 200, normal("f3", neutralFallback, 6)), standard},
		{"local fallback single 5 chapters 150 lines", mk(10, 150, normal("f4", singleFallback, 5)), standard},
		{"local fallback neutral 5 chapters 150 lines", mk(10, 150, normal("f5", neutralFallback, 5)), standard},
		{"local fallback brief", mk(2, 2, normal("g", fallback)), brief},
		{"local fallback single brief", mk(2, 2, normal("g2", singleFallback)), brief},
		{"local fallback neutral brief", mk(2, 2, normal("g3", neutralFallback)), brief},
		{"local fallback action", mk(1, 2, withAction(normal("h", fallback))), focus},
		{"local fallback single action", mk(1, 2, withAction(normal("h2", singleFallback))), focus},
		{"local fallback neutral action", mk(1, 2, withAction(normal("h3", neutralFallback))), focus},
		{"4 min 29 lines", mk(4, 29, normal("i", "直接摘要。")), brief},
		{"4 min 30 lines", mk(4, 30, normal("j", "直接摘要。")), standard},
		{"5 min 10 lines", mk(5, 10, normal("k", "直接摘要。")), standard},
	} {
		if got := tc.entry.level(); got != tc.want {
			t.Errorf("%s: level = %v, want %v", tc.name, got, tc.want)
		}
	}
	at := func(h int) int64 { return time.Date(2026, 1, 2, h, 0, 0, 0, time.UTC).UnixMilli() }
	listed := func(key string, h, minutes, lines, chapters int, p recordDisplayV2Prepared) gatewayEntry {
		g := segment{Key: hashID(key), From: at(h), To: at(h) + int64(minutes)*60000, Scene: "unknown", Lines: make([]line, lines)}
		for i := 0; i < chapters; i++ {
			p.chapters = append(p.chapters, recordDisplayV2ChapterOut{title: fmt.Sprintf("讨论%d", i+1)})
		}
		return gatewayEntry{g, p}
	}
	bigLocal := listed("big-local", 9, 90, 200, 6, normal("最长的本地整理", fallback))
	bigLocalSingle := listed("big-local-single", 9, 120, 260, 6, normal("单章本地整理", singleFallback))
	bigLocalNeutral := listed("big-local-neutral", 9, 150, 300, 6, normal("中性本地整理", neutralFallback))
	smallNormal := listed("small-normal", 10, 4, 20, 0, normal("短而真实", "直接摘要。"))
	normalFocus := listed("normal-focus", 11, 30, 10, 0, normal("模型重点", "直接摘要。"))
	action := listed("action", 12, 2, 5, 0, withAction(normal("含决定", "直接摘要。")))
	actionLocal := listed("action-local", 13, 2, 5, 0, withAction(normal("含决定的本地整理", fallback)))
	section := gatewayHighlights([]gatewayEntry{bigLocal, bigLocalSingle, bigLocalNeutral, smallNormal, normalFocus, action, actionLocal}, "2026-01-02", time.UTC)
	tiles := section.Items[0].Tiles
	if len(tiles) != 4 {
		t.Fatal("tiles", len(tiles))
	}
	wantTitles := []string{"含决定", "含决定的本地整理", "模型重点", "短而真实"}
	for i, want := range wantTitles {
		if tiles[i].Title != want {
			t.Fatalf("tile %d title = %q, want %q", i, tiles[i].Title, want)
		}
	}
	if tiles[0].Subtitle != "含 1 项决定" || !tiles[0].Active || tiles[0].Badge == nil || tiles[0].Badge.Text != "1 项决定" {
		t.Fatal("actionable tile", tiles[0])
	}
	if tiles[3].Subtitle != "20 条原文" || tiles[3].Active {
		t.Fatal("non-actionable tile", tiles[3])
	}
}

func TestGatewayVisualLocalFallbackRealBuilder(t *testing.T) {
	base := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	mkLine := func(i int, text string, at time.Time) digestLine {
		return digestLine{ID: hashID(fmt.Sprintf("real-fallback-%d-%s", i, text)), Text: text, At: at.UnixMilli(), End: at.Add(time.Second).UnixMilli()}
	}
	singleLines := []digestLine{mkLine(0, "核对投影幕布尺寸。", base)}
	single, ok := recordDigestHistoricalFallbackWithSecrets(singleLines, nil)
	if !ok || !strings.HasPrefix(single.Summary.Text, recordDigestFallbackSummarySinglePrefix) ||
		!strings.HasSuffix(single.Summary.Text, recordDigestFallbackSummarySingleSuffix) {
		t.Fatalf("single-label local fallback: %+v", single)
	}
	var multiLines []digestLine
	for i := range 26 {
		text, at := "核对投影幕布尺寸。", base.Add(time.Duration(i)*time.Second)
		if i >= 13 {
			text, at = "检查音响线路接口。", base.Add(2*time.Minute+time.Duration(i)*time.Second)
		}
		multiLines = append(multiLines, mkLine(i, text, at))
	}
	multi, ok := recordDigestHistoricalFallbackWithSecrets(multiLines, nil)
	if !ok || len(multi.Chapters) != 2 || !strings.HasPrefix(multi.Summary.Text, recordDigestFallbackSummaryAroundPrefix) ||
		!strings.HasSuffix(multi.Summary.Text, recordDigestFallbackSummaryAroundSuffix) {
		t.Fatalf("multi-label local fallback: %+v", multi)
	}
	neutral, ok := recordDigestHistoricalFallbackWithSecrets(singleLines, []string{recordDigestFallbackSummarySinglePrefix})
	if !ok || neutral.Title != recordDigestFallbackNeutralTitle || neutral.Summary.Text != recordDigestFallbackNeutralSummary {
		t.Fatalf("neutral local fallback: %+v", neutral)
	}
	model := recordDisplayV2Prepared{title: "模型摘要", summary: &recordDisplayV2Fact{text: "直接摘要。"}}
	if isLocalFallbackDigest(model) {
		t.Fatal("model digest misclassified as local fallback")
	}
	entries := []gatewayEntry{{segment{Key: hashID("real-fallback-model"), From: base.UnixMilli(), To: base.Add(2 * time.Minute).UnixMilli(), Scene: "unknown", Lines: make([]line, 5)}, model}}
	var fallbackTitles []string
	for i, d := range []recordDigest{single, multi, neutral} {
		p := recordDisplayV2Prepared{title: d.Title, summary: &recordDisplayV2Fact{text: d.Summary.Text}}
		if !isLocalFallbackDigest(p) {
			t.Fatalf("real builder fallback %d not recognized: %q", i, d.Summary.Text)
		}
		for range 6 {
			p.chapters = append(p.chapters, recordDisplayV2ChapterOut{title: "章节"})
		}
		e := gatewayEntry{segment{Key: hashID(fmt.Sprint("real-fallback-entry-", i)), From: base.UnixMilli(), To: base.Add(90 * time.Minute).UnixMilli(), Scene: "unknown", Lines: make([]line, 200)}, p}
		if e.level() != standard {
			t.Fatalf("real builder fallback %d promoted to %v", i, e.level())
		}
		action := p
		action.decisions = []recordDisplayV2Fact{{text: "确定安排。"}}
		if (gatewayEntry{e.group, action}).level() != focus {
			t.Fatalf("real builder fallback %d with decision lost focus", i)
		}
		fallbackTitles = append(fallbackTitles, d.Title)
		entries = append(entries, e)
	}
	tiles := gatewayHighlights(entries, "2026-01-02", time.UTC).Items[0].Tiles
	if len(tiles) != 4 || tiles[0].Title != "模型摘要" {
		t.Fatalf("real local fallbacks outranked model digest: %+v", tiles)
	}
	for i, want := range fallbackTitles {
		if tiles[i+1].Title != want {
			t.Fatalf("fallback tile %d title = %q, want %q", i+1, tiles[i+1].Title, want)
		}
	}
}

func TestGatewayVisualDetailPolish(t *testing.T) {
	z := zoneOf("Asia/Shanghai")
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, z)
	from := day.Add(9 * time.Hour)
	g := segment{Key: hashID("detail-polish"), Scene: "meeting", From: from.UnixMilli(), To: from.Add(30 * time.Minute).UnixMilli(), Lines: make([]line, 12)}
	p := recordDisplayV2Prepared{
		title:   "方案评审",
		summary: &recordDisplayV2Fact{text: "梳理核心结论。"},
		decisions: []recordDisplayV2Fact{{text: "确定安排。",
			evidence: []recordDisplayV2Evidence{{quote: "就按这个安排。", at: from.UnixMilli()}}}},
		followups: []recordDisplayV2Fact{{text: "复核场地。",
			evidence: []recordDisplayV2Evidence{{quote: "再核对一下场地。", at: from.Add(time.Minute).UnixMilli()}}}},
		chapters: []recordDisplayV2ChapterOut{
			{title: "开场讨论", summary: &recordDisplayV2Fact{text: "说明背景。"}, at: from.UnixMilli(), end: from.Add(2 * time.Minute).UnixMilli(), lineKeys: []string{hashID("l1"), hashID("l2"), hashID("l3")}},
			{title: "收尾确认", summary: &recordDisplayV2Fact{text: "确认分工。"}, at: from.Add(2 * time.Minute).UnixMilli(), end: from.Add(5 * time.Minute).UnixMilli(), lineKeys: []string{hashID("l4")}},
		},
	}
	s := &importer{cfg: config{Gateway: true}}
	for _, platform := range rdJournalPlatforms {
		t.Run(platform, func(t *testing.T) {
			st := readerState{Key: g.Key, Day: day.Format(time.DateOnly)}
			v := &wire.View{}
			s.episodeHeader(v, g, z, st, "", p)
			gatewaySummaryStream(v, g, p, z, &st)
			fitJournal(v, platform)
			checkVisualView(t, v)
			checkVisualLayout(t, v, platform)
			if v.Sections[0].Key != "episode" || v.Sections[0].Title != "本场概览" {
				t.Fatal("gateway episode section title", v.Sections[0].Key, v.Sections[0].Title)
			}
			head := v.Sections[0].Items[0]
			if head.Type != wire.ComponentHeader || head.Facts[1].Value != "2 章" || len(head.Badges) != 3 ||
				head.Badges[0].Text != "1 项决定" || head.Badges[1].Text != "1 项后续待核对" || !strings.Contains(head.Badges[2].Text, "会议") {
				t.Fatal("header badges or facts", head.Badges, head.Facts)
			}
			for _, b := range head.Badges {
				if strings.Contains(b.Text, "章") {
					t.Fatal("duplicate chapter badge", b.Text)
				}
			}
			wantRows := []struct {
				avatar, title, sub string
				lines              int
			}{
				{"01", "开场讨论", "09:00 – 09:02 · 2 分钟 · 3 条原文", 3},
				{"02", "收尾确认", "09:02 – 09:05 · 3 分钟 · 1 条原文", 1},
			}
			for i, want := range wantRows {
				sec := v.Sections[4+i]
				if len(sec.Items) != 2 {
					t.Fatal("chapter section items", i, len(sec.Items))
				}
				row := sec.Items[0]
				if row.Type != "row" || row.Avatar == nil || row.Avatar.Text != want.avatar || row.Title != want.title || row.Value != "" ||
					row.Subtitle != want.sub || row.Action == nil || row.Action.ID != "chapter_raw" || row.Action.Push == nil || row.Action.Push.Title != want.title {
					t.Fatalf("chapter row %d: %+v", i, row)
				}
			}
		})
	}
	plain := &importer{}
	v := &wire.View{}
	plain.episodeHeader(v, g, z, readerState{Key: g.Key, Day: day.Format(time.DateOnly)}, "", p)
	if v.Sections[0].Key != "episode" || v.Sections[0].Title != g.label() || v.Title != "会话详情" {
		t.Fatal("non-gateway episode header changed", v.Sections[0].Title, v.Title)
	}
}
