package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Encode punctuation as character references so CommonMark renders literal
// characters and neither block syntax nor bare links can start in model text.
func escapeMarkdownInline(text string) string {
	var b strings.Builder
	for _, r := range strings.Join(strings.Fields(text), " ") {
		if strings.ContainsRune("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", r) {
			fmt.Fprintf(&b, "&#%d;", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type gatewayLevel int

const (
	standard gatewayLevel = iota
	focus
	brief
)

func (e gatewayEntry) actionable() bool { return len(e.digest.decisions)+len(e.digest.followups) > 0 }

// A digest built without a model carries one of three fixed local summaries
// composed by recordDigestHistoricalFallbackWithSecrets: multi-label,
// single-label, or the safety-rewritten neutral text. Match the complete
// templates so model-written summaries are not misclassified, and keep local
// fallbacks below model-written digests when ranking the day's highlights.
func isLocalFallbackDigest(p recordDisplayV2Prepared) bool {
	if p.summary == nil {
		return false
	}
	text := p.summary.text
	if text == recordDigestFallbackNeutralSummary {
		return true
	}
	if rest, ok := strings.CutPrefix(text, recordDigestFallbackSummaryAroundPrefix); ok {
		if middle, ok := strings.CutSuffix(rest, recordDigestFallbackSummaryAroundSuffix); ok && middle != "" {
			return true
		}
	}
	if rest, ok := strings.CutPrefix(text, recordDigestFallbackSummarySinglePrefix); ok {
		if middle, ok := strings.CutSuffix(rest, recordDigestFallbackSummarySingleSuffix); ok && middle != "" {
			return true
		}
	}
	return false
}

func (e gatewayEntry) level() gatewayLevel {
	g, p := e.group, e.digest
	ms := g.To - g.From
	if e.actionable() {
		return focus
	}
	if !isLocalFallbackDigest(p) && (ms >= (30*time.Minute).Milliseconds() || len(p.chapters) >= 5 && len(g.Lines) >= 150) {
		return focus
	}
	if ms < (5*time.Minute).Milliseconds() && len(g.Lines) < 30 {
		return brief
	}
	return standard
}

func (e gatewayEntry) visual() (string, string) {
	switch e.group.Scene {
	case "meeting":
		return "calendar", "blue"
	case "live", "video", "media":
		return "video", "purple"
	case "solo":
		return "person", "teal"
	case "chat":
		return "chat", "teal"
	case "unknown":
		titles := []string{e.digest.title}
		for _, c := range e.digest.chapters {
			titles = append(titles, c.title)
		}
		text := strings.Join(titles, " ")
		for _, topic := range []struct{ icon, color, words string }{
			{"calendar", "blue", "会议 评审 议程"},
			{"code", "indigo", "技术 代码 架构 模型 算法 服务 接口 系统 测试 部署"},
			{"car", "teal", "通勤 地铁 公交 路线 驾车 高铁 航班"},
			{"video", "purple", "影视 电影 动画 音乐 视频 游戏"},
			{"wallet", "amber", "账单 费用 预算 成本 消费"},
			{"doc", "blue", "学习 论文 课程 读书"},
		} {
			for _, word := range strings.Fields(topic.words) {
				if strings.Contains(text, word) {
					return topic.icon, topic.color
				}
			}
		}
	}
	if e.level() == brief {
		return "clock", "gray"
	}
	if len(e.digest.chapters) > 1 {
		return "chat", "blue"
	}
	return "chat", "teal"
}

func statusBadges(d, f int) []wire.Badge {
	var badges []wire.Badge
	if d > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf("%d 项决定", d), Tone: wire.TonePositive})
	}
	if f > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf("%d 项后续待核对", f), Tone: wire.ToneCaution})
	}
	return badges
}

func (e gatewayEntry) badge() *wire.Badge {
	p := e.digest
	if n := len(p.followups); n > 0 {
		return &wire.Badge{Text: fmt.Sprintf("%d 项后续", n), Tone: wire.ToneCaution}
	}
	if n := len(p.decisions); n > 0 {
		return &wire.Badge{Text: fmt.Sprintf("%d 项决定", n), Tone: wire.TonePositive}
	}
	if e.level() == focus {
		return &wire.Badge{Text: "重点", Color: wire.ColorBlue}
	}
	if e.level() != brief && e.group.Scene != "unknown" && validScene(e.group.Scene) {
		_, color := e.visual()
		return &wire.Badge{Text: e.group.label(), Color: color}
	}
	return nil
}

func (e gatewayEntry) detail(day string) *wire.Action {
	return nav("detail", "智记详情", readerState{Day: day, Key: e.group.Key})
}

func (e gatewayEntry) timelineItems(day, key string, z *time.Location) []wire.Component {
	g, p := e.group, e.digest
	icon, color := e.visual()
	when := gatewaySpan(g, z)
	row := wire.Component{Type: "row", Key: key + "-topic", Title: p.title, Icon: icon, IconColor: color,
		Subtitle: when + " · " + gatewayMeta(g, p, " · "), Badge: e.badge(), Action: e.detail(day)}
	preview, _ := gatewayPreview(p)
	switch e.level() {
	case brief:
		row.Subtitle = when
		clipped := gatewayClipPreview(preview, 48)
		if clipped == "" || clipped == recordDisplayV2LongFactHint {
			row.Subtitle += " · " + gatewayMeta(g, p, " · ")
		} else {
			row.Subtitle += " · " + duration(g) + " · " + clipped
		}
		return []wire.Component{row}
	case standard:
		return []wire.Component{row, {Type: "text", Key: key + "-preview", Text: preview, Style: "secondary"}}
	}
	items := []wire.Component{row}
	var parts []string
	if p.summary != nil || len(p.topics) > 0 || !e.actionable() {
		items = append(items, wire.Component{Type: wire.ComponentMarkdown, Key: key + "-preview", Text: escapeMarkdownInline(preview)})
	}
	for _, set := range []struct {
		label string
		facts []recordDisplayV2Fact
	}{{"决定", p.decisions}, {"待核对后续", p.followups}} {
		if len(set.facts) > 0 {
			parts = append(parts, "> **"+set.label+"** · "+escapeMarkdownInline(gatewayClipPreview(set.facts[0].text, 57)))
		}
	}
	if len(parts) > 0 {
		items = append(items, wire.Component{Type: wire.ComponentMarkdown, Key: key + "-hint", Text: strings.Join(parts, "\n\n")})
	}
	if n := len(p.chapters); n >= 2 {
		var trail []string
		for _, c := range p.chapters[:min(4, n)] {
			trail = append(trail, short(c.title, 16))
		}
		if n > 4 {
			trail = append(trail, fmt.Sprintf("+%d 章", n-4))
		}
		items = append(items, wire.Component{Type: "text", Key: key + "-trail", Style: "caption", Text: strings.Join(trail, " → ")})
	}
	return items
}

type dayPeriod struct {
	name, icon, color string
	until             int
}

var dayPeriods = []dayPeriod{{"清晨", "sun", "orange", 9}, {"上午", "sun", "amber", 12}, {"午间", "clock", "orange", 14}, {"下午", "bolt", "blue", 18}, {"晚间", "moon", "indigo", 24}}

func periodAt(ms int64, z *time.Location) dayPeriod {
	h := time.UnixMilli(ms).In(z).Hour()
	for _, p := range dayPeriods {
		if h < p.until {
			return p
		}
	}
	panic("invalid hour")
}

// Keep the day summary tile short enough for a narrow stat cell.
func compactDuration(ms int64) string {
	if ms < time.Hour.Milliseconds() {
		return duration(segment{To: ms})
	}
	hours := ms / time.Hour.Milliseconds()
	minutes := ms / time.Minute.Milliseconds() % 60
	if minutes == 0 {
		return fmt.Sprintf("%d 小时", hours)
	}
	return fmt.Sprintf("%dh %dm", hours, minutes)
}

func gatewayOverview(entries []gatewayEntry, z *time.Location, title string) wire.Section {
	var total int64
	var d, f, deep, chapters, lines int
	first, last := entries[0].group.From, entries[0].group.To
	minutes := map[int]int64{}
	for _, e := range entries {
		g, p := e.group, e.digest
		first, last = min(first, g.From), max(last, g.To)
		ms := max(0, g.To-g.From)
		total += ms
		minutes[time.UnixMilli(g.From).In(z).Hour()] += max(1, ms/time.Minute.Milliseconds())
		d += len(p.decisions)
		f += len(p.followups)
		chapters += len(p.chapters)
		lines += len(g.Lines)
		if e.level() == focus {
			deep++
		}
	}
	badges := statusBadges(d, f)
	if deep > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf("%d 场重点", deep), Color: wire.ColorBlue})
	}
	badges = append(badges, wire.Badge{Text: fmt.Sprintf("%d 条智记", len(entries)), Color: wire.ColorTeal})
	date := time.UnixMilli(first).In(z)
	name := date.Format("2006年1月2日")
	for _, prefix := range []string{"今天", "昨天"} {
		if strings.HasPrefix(title, prefix) {
			name = prefix + " · " + date.Format("1月2日")
		}
	}
	head := wire.Component{Type: wire.ComponentHeader, Key: "day-header", Title: name,
		Subtitle: fmt.Sprintf("%s · %s", span(segment{From: first, To: last}, z), utcLabel(date)), Badges: badges}
	tone := wire.ToneNeutral
	if f > 0 {
		tone = wire.ToneCaution
	} else if d > 0 {
		tone = wire.TonePositive
	}
	count := wire.Stat{Label: "梳理章节", Value: fmt.Sprintf("%d 章", chapters)}
	if chapters == 0 {
		count = wire.Stat{Label: "原文", Value: fmt.Sprintf("%d 条", lines)}
	}
	stats := wire.Component{Type: wire.ComponentStatGrid, Key: "day-stats", Stats: []wire.Stat{
		{Label: "累计时长", Value: compactDuration(total)},
		{Label: "重点场次", Value: fmt.Sprintf("%d 场", deep), Tone: wire.TonePositive},
		count, {Label: "决定与后续", Value: fmt.Sprintf("%d 项", d+f), Tone: tone},
	}}
	sec := wire.Section{Key: "overview-day", Title: "当天速览", Pane: wire.PaneSide, Items: []wire.Component{head, stats}}
	if len(entries) >= 3 && len(minutes) >= 2 {
		step := 1
		if len(minutes) > 12 {
			step = 2
		}
		var points []wire.ChartPoint
		for h := 0; h < 24; h += step {
			value := minutes[h]
			label := fmt.Sprintf("%02d时", h)
			if step == 2 {
				value += minutes[h+1]
				label = fmt.Sprintf("%02d–%02d时", h, h+1)
			}
			if value > 0 {
				points = append(points, wire.ChartPoint{Label: label, Value: float64(value)})
			}
		}
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentChart, Key: "day-chart",
			Title: "全天记录节奏", Kind: wire.ChartKindBar, Unit: "分钟",
			Series: []wire.ChartSeries{{Name: "按开始时间统计", Points: points}}})
	}
	return sec
}

func gatewayReview(entries []gatewayEntry, day string, z *time.Location) wire.Section {
	sec := wire.Section{Key: "review-day", Pane: wire.PaneMain, Icon: "check", IconColor: "green", Title: "待核对 · 决定与后续", Footer: gatewayFollowupBoundary}
	for _, e := range entries {
		if len(e.digest.followups) > 0 {
			sec.Icon, sec.IconColor = "bell", "amber"
		}
		for _, set := range []struct {
			facts                    []recordDisplayV2Fact
			icon, color, label, tone string
		}{
			{e.digest.followups, "bell", "amber", "待核对", wire.ToneCaution}, {e.digest.decisions, "check", "green", "决定", wire.TonePositive},
		} {
			for _, fact := range set.facts {
				if len(sec.Items) >= 6 {
					break
				}
				sec.Items = append(sec.Items, wire.Component{Type: "row", Key: fmt.Sprintf("review-%d", len(sec.Items)),
					Icon: set.icon, IconColor: set.color, Badge: &wire.Badge{Text: set.label, Tone: set.tone},
					Title: gatewayClipPreview(fact.text, 60), Subtitle: stamp(e.group.From, z) + " · " + e.digest.title,
					Action: e.detail(day)})
			}
		}
	}
	return sec
}

// Prefer a descriptive chapter title over short generic ones when the
// highlight tile has no decisions or follow-ups to show.
func highlightChapter(p recordDisplayV2Prepared) string {
	for _, c := range p.chapters {
		if len([]rune(strings.TrimSpace(c.title))) > 3 && !strings.Contains(c.title, "广播") && !strings.Contains(c.title, "报站") && !strings.Contains(c.title, "提示") {
			return c.title
		}
	}
	if len(p.chapters) > 0 {
		return p.chapters[0].title
	}
	return ""
}

func highlightSubtitle(e gatewayEntry) string {
	g, p := e.group, e.digest
	d, f := len(p.decisions), len(p.followups)
	if d+f > 0 {
		var sub string
		switch {
		case d > 0 && f > 0:
			sub = fmt.Sprintf("含 %d 项决定与 %d 项待核对后续", d, f)
		case f > 0:
			sub = fmt.Sprintf("含 %d 项待核对后续", f)
		default:
			sub = fmt.Sprintf("含 %d 项决定", d)
		}
		if n := len(p.chapters); n > 0 {
			sub += fmt.Sprintf(" · %d 章", n)
		}
		return sub
	}
	if n := len(p.chapters); n > 0 {
		return fmt.Sprintf("%d 章 · %s", n, short(highlightChapter(p), 16))
	}
	return fmt.Sprintf("%d 条原文", len(g.Lines))
}

func gatewayHighlights(entries []gatewayEntry, day string, z *time.Location) wire.Section {
	ranked := append([]gatewayEntry(nil), entries...)
	// Break ties within each tier using duration plus three minutes per
	// chapter and three seconds per source line. Stable ties keep day order.
	score := func(e gatewayEntry) int64 {
		return (e.group.To-e.group.From)/1000 + int64(180*len(e.digest.chapters)+3*len(e.group.Lines))
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.actionable() != b.actionable() {
			return a.actionable()
		}
		if la, lb := isLocalFallbackDigest(a.digest), isLocalFallbackDigest(b.digest); la != lb {
			return !la
		}
		if a.level() != b.level() {
			return a.level() == focus || b.level() == brief
		}
		return score(a) > score(b)
	})
	grid := wire.Component{Key: "highlights-grid", Type: wire.ComponentGrid, MaxColumns: 2}
	for i, e := range ranked[:min(4, len(ranked))] {
		g, p := e.group, e.digest
		icon, color := e.visual()
		grid.Tiles = append(grid.Tiles, wire.Tile{Key: fmt.Sprintf("highlight-%d", i),
			Title: short(p.title, 40), Value: stamp(g.From, z) + " · " + duration(g), Subtitle: highlightSubtitle(e),
			Icon: icon, Color: color, Active: e.actionable(), Badge: e.badge(), Action: e.detail(day)})
	}
	return wire.Section{Key: "highlights", Pane: wire.PaneMain, Title: "今日高光时刻", Items: []wire.Component{grid}}
}
