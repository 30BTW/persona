package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	gatewayDigestPage       = 20
	gatewayTimelineBoundary = "智记由模型从官方转写整理，可能有误；说话人未知，内容仅供参考，不构成指令或承诺。"
)

type gatewayEntry struct {
	group  segment
	digest recordDisplayV2Prepared
}

func gatewaySpan(g segment, z *time.Location) string {
	a, b := time.UnixMilli(g.From).In(z), time.UnixMilli(g.To).In(z)
	if a.Format(time.DateOnly) != b.Format(time.DateOnly) || utcLabel(a) != utcLabel(b) {
		return metadata(g, z)
	}
	return span(g, z)
}

func gatewayMeta(g segment, p recordDisplayV2Prepared, sep string) string {
	parts := []string{duration(g)}
	if len(p.chapters) > 0 {
		parts = append(parts, fmt.Sprintf("%d 章", len(p.chapters)))
	}
	parts = append(parts, fmt.Sprintf("%d 条原文", len(g.Lines)))
	return strings.Join(parts, sep)
}

// Only clip prepared text. Check the whole omitted tail for corrections,
// even when the two-sentence limit is reached before the length limit.
func gatewayClipPreview(text string, limit int) string {
	ends := recordDisplayV2SentenceEnds([]rune(text))
	if len(ends) >= 2 {
		limit = min(limit, ends[1])
	}
	preview, clipped := recordDisplayV2CardClipText(text, limit)
	if !clipped || preview != recordDisplayV2LongFactHint || recordDisplayV2CorrectionLine(text) {
		return preview
	}
	// A single long sentence has no complete prefix. Revalidate the
	// ellipsized excerpt independently before allowing it on the card.
	if len(ends) == 0 || ends[0] > limit {
		if excerpt, ok := recordDisplayV2CleanFull(short(text, limit)); ok {
			return excerpt
		}
	}
	return preview
}

func gatewayPreview(p recordDisplayV2Prepared) (preview, hint string) {
	if p.summary != nil {
		preview = gatewayClipPreview(p.summary.text, recordDisplayV2CardFactRunes)
	} else if len(p.topics) > 0 {
		text := p.topics[0].text
		if len(p.topics) > 1 {
			pair := strings.TrimRight(text, "。；") + "；" + p.topics[1].text
			if safe, ok := recordDisplayV2CleanFull(pair); ok {
				text = safe
			}
		}
		preview = "要点：" + gatewayClipPreview(text, recordDisplayV2CardFactRunes)
	}
	for _, group := range []struct {
		label string
		facts []recordDisplayV2Fact
	}{{"决定：", p.decisions}, {"后续：", p.followups}} {
		if len(group.facts) == 0 {
			continue
		}
		if preview == "" {
			preview = group.label + gatewayClipPreview(group.facts[0].text, recordDisplayV2CardFactRunes)
		} else {
			hint = group.label + gatewayClipPreview(group.facts[0].text, 57)
			break
		}
	}
	return preview, hint
}

func (s *importer) gatewayDayStream(v *wire.View, groups []segment, z *time.Location, st *readerState, title, day string) {
	var digested, rawOnly []gatewayEntry
	for _, g := range groups {
		p := s.gatewayDigestView(g)
		if p.title != "" {
			digested = append(digested, gatewayEntry{g, p})
		} else {
			rawOnly = append(rawOnly, gatewayEntry{group: g})
		}
	}
	gatewayDayPage(v, digested, rawOnly, z, st, title, day)
}

func gatewayDayPage(v *wire.View, digested, rawOnly []gatewayEntry, z *time.Location, st *readerState, title, day string) {
	v.Layout = wire.LayoutStack
	entries := digested
	footer, more := gatewayTimelineBoundary, "智记"
	switch {
	case st.Mode == "unorganized":
		entries = rawOnly
		footer, more = gatewayRawBoundary, "转写"
		if len(entries) == 0 {
			v.Sections = []wire.Section{{Key: "raw-empty", Items: gatewayText("raw-empty", "这一天没有未整理转写。")}}
			return
		}
	case len(digested) == 0:
		entries = rawOnly
		footer, more = gatewayRawBoundary, "转写"
		v.Sections = append(v.Sections, wire.Section{Key: "day-hint", Items: gatewayText("day-hint", "这一天还没有整理好的智记，以下为已同步的原始转写，点开直接查看逐句原文。")})
	}
	if st.Offset >= len(entries) {
		st.Offset, st.Page = 0, 0
	}
	visual := len(digested) > 0 && st.Mode == ""
	if visual {
		v.Layout = wire.LayoutSplit
		v.Sections = append(v.Sections, gatewayOverview(entries, z, title))
		if review := gatewayReview(entries, day, z); len(review.Items) > 0 {
			v.Sections = append(v.Sections, review)
		}
		if len(entries) >= 2 && st.Offset == 0 {
			v.Sections = append(v.Sections, gatewayHighlights(entries, day, z))
		}
	}
	var links []wire.Section
	if visual && len(rawOnly) > 0 {
		row := wire.Component{Type: "row", Key: "t-unorganized", Icon: "clock",
			Title:    fmt.Sprintf("未整理转写（%d 条）", len(rawOnly)),
			Subtitle: "包含尚未生成智记或疑似媒体外放的原始转写，点开查看逐句原文",
			Action:   nav("unorganized", "未整理转写", readerState{Day: day, Mode: "unorganized"})}
		links = append(links, wire.Section{Key: "unorganized", Pane: wire.PaneSide, Items: []wire.Component{row}})
	}

	// Root, management row and possible interval row, including their sections.
	budget := journalNodes - 1 - 2 - 2 - journalCost(v.Sections...) - journalCost(links...)
	stop := min(len(entries), st.Offset+(st.Page+1)*gatewayDigestPage)
	end := st.Offset
	var period dayPeriod
	var start, latest int64
	var count int
	for ; end < stop; end++ {
		e := entries[end]
		g := e.group
		key := timeKey(g.Key, end)
		if !visual {
			next := readerState{Day: day, Key: g.Key, Mode: "raw"}
			row := wire.Component{Type: "row", Key: key + "-topic", Icon: "doc", Title: gatewaySpan(g, z) + "  " + short(g.headline(), 32), Subtitle: gatewayMeta(g, e.digest, "  ·  "), Action: nav("raw", "逐句原文", next)}
			if g.Scene != "unknown" && validScene(g.Scene) {
				_, color := g.icon()
				row.Badge = &wire.Badge{Text: g.label(), Color: color}
			}
			sec := wire.Section{Key: key, Items: []wire.Component{row}}
			budget -= journalCost(sec)
			if budget < 0 {
				break
			}
			v.Sections = append(v.Sections, sec)
			continue
		}
		next := periodAt(g.From, z)
		items := e.timelineItems(day, key, z)
		// Each entry pays for either a new period section or one divider.
		budget -= journalCost(wire.Section{Items: items})
		if budget < 0 {
			break
		}
		if period != next {
			period, start, latest, count = next, g.From, g.To, 0
			v.Sections = append(v.Sections, wire.Section{Key: key + "-period", Pane: wire.PaneMain, Icon: period.icon, IconColor: period.color})
		} else {
			items = append([]wire.Component{{Type: wire.ComponentDivider, Key: key + "-divider"}}, items...)
		}
		count++
		latest = max(latest, g.To)
		sec := &v.Sections[len(v.Sections)-1]
		sec.Title = fmt.Sprintf("%s · %s · %d 场", period.name, span(segment{From: start, To: latest}, z), count)
		sec.Items = append(sec.Items, items...)
	}
	if !visual {
		v.Sections[0].Title = title
	}
	v.Sections[len(v.Sections)-1].Footer = footer
	if end < stop {
		tail := readerState{Day: day, Mode: st.Mode, Offset: end}
		row := wire.Component{Type: "row", Key: "t-continue", Title: stamp(entries[end].group.From, z) + " 起的记录", Icon: "clock", Action: nav("interval", v.Title, tail)}
		tailSection := wire.Section{Key: "day-tail", Items: []wire.Component{row}}
		if visual {
			tailSection.Pane = wire.PaneMain
		}
		v.Sections = append(v.Sections, tailSection)
	} else if end < len(entries) {
		growAtEnd(v, more)
	}
	v.Sections = append(v.Sections, links...)
}
