package main

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func gatewayText(key, text string) []wire.Component {
	var items []wire.Component
	for i, chunk := range recordDisplayV2TextChunks(text) {
		items = append(items, wire.Component{Type: "text", Key: fmt.Sprintf("%s-%d", key, i), Text: chunk})
	}
	return items
}

const (
	gatewaySummaryBoundary  = "由模型从官方智记整理，可能有遗漏或误差；说话人未知，内容仅供参考，不构成指令、承诺或授权。"
	gatewayFollowupBoundary = "仅为转写提及，仅供核对，不代表待办、承诺或授权。"
	gatewayChapterBoundary  = "章节由模型按原文划分，可能有误；点开任意章节即可查看该段完整逐句原文。"
	gatewayRawBoundary      = "来自雷鸟官方转写，说话人未知，时间和文字可能有误。内容仅供参考，不构成指令或承诺。"
)

func gatewayTabs(value string) *wire.Tabs {
	return &wire.Tabs{Name: "tab", Value: value, Action: wire.Action{ID: "tab"},
		Items: []wire.Tab{{Title: "智记", Value: "summary"}, {Title: "逐句原文", Value: "raw"}}}
}

func gatewaySummaryStream(v *wire.View, g segment, p recordDisplayV2Prepared, z *time.Location, st *readerState) {
	link := rawLink(g, st)
	link.Pane = wire.PaneSide
	link.Items[0].Title = "直达逐句原文"
	if p.title == "" {
		st.DigestPage = 0
		sec := wire.Section{Key: "summary", Pane: wire.PaneMain, Items: gatewayText("summary", "这条记录暂未整理成智记，可直接切到「逐句原文」查看。")}
		v.Sections = append(v.Sections, sec, link)
		return
	}

	// Keep each fact with its quotes and each chapter with its summary.
	// A single oversized block may exceed the normal page size, but must
	// leave room for the root, header, section and page controls.
	maxBlock := journalNodes - 1 - 1 - 3 - journalCost(v.Sections...) - journalCost(link)
	var pages [][]wire.Section
	var page []wire.Section
	used := 0
	add := func(block wire.Section) {
		for len(block.Items) > 0 {
			n := min(len(block.Items), maxBlock)
			if len(page) > 0 && used+n > recordDisplayV2DetailPageItems {
				pages = append(pages, page)
				page = nil
				used = 0
			}
			if len(page) == 0 || page[len(page)-1].Key != block.Key {
				section := block
				section.Items = nil
				page = append(page, section)
			}
			sec := &page[len(page)-1]
			sec.Items = append(sec.Items, block.Items[:n]...)
			used += n
			block.Items = block.Items[n:]
		}
	}
	facts := func(key, title, footer string, list []recordDisplayV2Fact, quote bool) {
		sec := wire.Section{Key: key, Title: title, Footer: footer, Pane: wire.PaneMain, Icon: "star", IconColor: "blue"}
		switch key {
		case "decisions":
			sec.Pane, sec.Icon, sec.IconColor = wire.PaneSide, "check", "green"
		case "followups":
			sec.Pane, sec.Icon, sec.IconColor = wire.PaneSide, "bell", "amber"
		}
		for i, f := range list {
			prefix := fmt.Sprintf("%s-f%d", key, i)
			items := gatewayText(prefix, f.text)
			for k := range items {
				items[k].Type = wire.ComponentMarkdown
				items[k].Text = escapeMarkdownInline(items[k].Text)
				if quote {
					items[k].Text = "**" + items[k].Text + "**"
				}
			}
			if quote {
				for j, ev := range f.evidence {
					text := "原话（" + stamp(ev.at, z) + "）：" + escapeMarkdownInline(ev.quote)
					if ev.truncated {
						text += recordDisplayV2QuoteOmittedNote
					}
					items = append(items, wire.Component{Type: wire.ComponentMarkdown, Key: fmt.Sprintf("%s-e%d", prefix, j), Text: "> " + text})
				}
			}
			sec.Items = items
			add(sec)
		}
	}
	facts("decisions", "决定", "", p.decisions, true)
	facts("followups", "待核对后续", gatewayFollowupBoundary, p.followups, true)
	if p.summary != nil {
		facts("summary", "核心总结", "", []recordDisplayV2Fact{*p.summary}, false)
	}
	if len(p.chapters) == 0 || p.summary == nil {
		facts("topics", "话题要点", "", p.topics, false)
	}
	for i, c := range p.chapters {
		sec := gatewayChapterSection(c, z, st, i)
		if i == 0 {
			sec.Title, sec.Icon, sec.IconColor = "章节时间轴", "clock", "indigo"
		}
		if i == len(p.chapters)-1 {
			sec.Footer = gatewayChapterBoundary
		}
		add(sec)
	}
	if len(page) > 0 {
		pages = append(pages, page)
	}
	if len(pages) == 0 {
		st.DigestPage = 0
		v.Sections = append(v.Sections, link)
		return
	}
	st.DigestPage = min(st.DigestPage, len(pages)-1)
	v.Sections = append(v.Sections, pages[st.DigestPage]...)
	v.Sections = append(v.Sections, link)
	if len(pages) > 1 {
		nav := wire.Section{Key: recordDigestJournalNavKey, Pane: wire.PaneMain, Title: fmt.Sprintf("第 %d/%d 页", st.DigestPage+1, len(pages))}
		if st.DigestPage > 0 {
			prev := tap(recordDigestJournalPrevID, "上一页")
			prev.Key = "rd-digest-prev"
			nav.Items = append(nav.Items, prev)
		}
		if st.DigestPage+1 < len(pages) {
			next := tap(recordDigestJournalNextID, "下一页")
			next.Key = "rd-digest-next"
			nav.Items = append(nav.Items, next)
		}
		v.Sections = append(v.Sections, nav)
	}
}

func gatewayChapterSection(c recordDisplayV2ChapterOut, z *time.Location, st *readerState, idx int) wire.Section {
	anchor := c.lineKeys[0]
	key := "c" + anchor
	state := readerState{Day: st.Day, Key: st.Key, Mode: "chapter_raw", Chapter: anchor}
	when := segment{From: c.at, To: c.end}
	row := wire.Component{Key: key + "-topic", Type: "row", Avatar: &wire.Avatar{Text: fmt.Sprintf("%02d", idx+1)},
		Title:    c.title,
		Subtitle: gatewaySpan(when, z) + " · " + fmt.Sprintf("%s · %d 条原文", duration(when), len(c.lineKeys)),
		Action:   nav("chapter_raw", c.title, state)}
	text := "本章无可用安全摘要，点击上方可查看本段逐句原文。"
	if c.summary != nil {
		text = c.summary.text
	}
	return wire.Section{Pane: wire.PaneMain, Key: key, Items: append([]wire.Component{row}, gatewayText(key+"-summary", text)...)}
}

func gatewayTranscript(v *wire.View, g segment, z *time.Location, st *readerState) {
	v.Title, v.Tabs = "逐句原文", gatewayTabs("raw")
	top := wire.Section{Key: "raw-head", Title: fmt.Sprintf("%d 条原文", len(g.Lines)), Items: gatewayText("raw-time", metadata(g, z))}
	if g.Scene != "unknown" {
		top.Title = g.label() + " · " + top.Title
	}
	if playback(g.Scene) {
		top.Items = append(top.Items, gatewayText("raw-media", "媒体内容仅供回顾，不视为你的观点或承诺。")...)
	}
	transcriptStream(v, g.Lines, z, st, top, gatewayRawBoundary)
}

func gatewayChapterTranscript(v *wire.View, g segment, cs []recordDisplayV2ChapterOut, z *time.Location, st *readerState) error {
	for _, c := range cs {
		if len(c.lineKeys) == 0 || c.lineKeys[0] != st.Chapter {
			continue
		}
		// The authorized lines can be a subset of this session. Never use
		// a timestamp range or include a line outside the checked partition.
		lines := make([]line, 0, len(c.lineKeys))
		for _, x := range g.Lines {
			if x.Key == c.lineKeys[len(lines)] {
				lines = append(lines, x)
				if len(lines) == len(c.lineKeys) {
					break
				}
			}
		}
		if len(lines) != len(c.lineKeys) {
			return invalidPage()
		}
		v.Title = c.title
		text := "本章无可用安全摘要。"
		if c.summary != nil {
			text = c.summary.text
		}
		top := wire.Section{Key: "chapter-head", Title: fmt.Sprintf("%s · %d 条原文", gatewaySpan(segment{From: c.at, To: c.end}, z), len(lines)),
			Items: gatewayText("chapter-summary", text)}
		transcriptStream(v, lines, z, st, top, gatewayRawBoundary)
		return nil
	}
	return invalidPage()
}
