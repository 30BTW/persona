package main

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	shortReplyMaxLen  = 420
	summaryHardLimit  = 900
	summaryTrimTarget = 650
	plainLongTarget   = 360
	minDetailsNonWS   = 40
	lightReplyMaxLen  = 4500
	maxCardTables     = 2
	maxCardTableCols  = 5
)

var (
	cardHeading23Re         = regexp.MustCompile(`^#{2,3}\s+`)
	cardHRLineRe            = regexp.MustCompile(`^-{3,}\s*$`)
	cardTableSepRe          = regexp.MustCompile(`\|\s*:?-{3,}`)
	cardCoreConclusionRe    = regexp.MustCompile(`^#{2,3}\s+(?:[一二三四五六七八九十\d]+[、.．]\s*)?(?:\*\*)?核心结论`)
	cardFenceRe             = regexp.MustCompile("^(`{3,}|~{3,})")
	nativeMentionTag        = regexp.MustCompile(`(?is)<\s*/?\s*at\b[^>]*>`)
	atAllTagFullRe          = regexp.MustCompile(`(?is)<at\b[^>]*\b(?:user_id|id)\s*=\s*["']?\s*all\s*["']?[^>]*>.*?</at>`)
	atAllTagOpenRe          = regexp.MustCompile(`(?i)<at\b[^>]*\b(?:user_id|id)\s*=\s*["']?\s*all\s*["']?[^>]*>`)
	atAllPlainZHRe          = regexp.MustCompile(`@所有人`)
	atAllPlainENRe          = regexp.MustCompile(`(?i)(^|[^\w./-])@all($|[^\w.-])`)
	validFeishuOpenChatIDRe = regexp.MustCompile(`^oc_[A-Za-z0-9_-]{1,128}$`)
)

// feishuChatApplink returns a Feishu client applink opening the target group chat
// when chatID is a valid open_chat_id ("oc_..."), or "" otherwise.
func feishuChatApplink(chatID string) string {
	cid := strings.TrimSpace(chatID)
	if !validFeishuOpenChatIDRe.MatchString(cid) {
		return ""
	}
	return "https://applink.feishu.cn/client/chat/open?openChatId=" + url.QueryEscape(cid)
}

// Only the member resolver may generate active mentions.
// Remove native tags before bounding the visible text.
func sanitizeReplyText(raw string, maxRunes int) string {
	stripped := stripOncallMetaBlocks(raw)
	stripped = atAllTagFullRe.ReplaceAllString(stripped, "")
	stripped = atAllTagOpenRe.ReplaceAllString(stripped, "")
	stripped = atAllPlainZHRe.ReplaceAllString(stripped, "")
	for i := 0; i < 4; i++ {
		next := atAllPlainENRe.ReplaceAllString(stripped, "$1$2")
		if next == stripped {
			break
		}
		stripped = next
	}
	stripped = strings.TrimSpace(nativeMentionTag.ReplaceAllString(stripped, ""))
	// Removing a nested tag must never leave another active tag.
	if nativeMentionTag.MatchString(stripped) {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = lightReplyMaxLen
	}
	runes := []rune(stripped)
	if len(runes) > maxRunes {
		stripped = strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
	}
	return stripped
}

func formatReplyMentionTag(m oncallReplyMention, format string) string {
	oid := strings.TrimSpace(m.OpenID)
	if oid == "" {
		return ""
	}
	if format == "text" {
		label := nonEmpty(sanitizeHandoffField(m.Name, maxHandoffTargetRunes), cardText("同事"))
		return fmt.Sprintf(`<at user_id="%s">%s</at>`, oid, label)
	}
	return fmt.Sprintf(`<at id="%s"></at>`, oid)
}

func replaceInlineMentionByName(text, name, tag string) (string, bool) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" || tag == "" {
		return text, false
	}
	replaced := false
	angleToken := "@<" + cleanName + ">"
	if strings.Contains(text, angleToken) {
		text = strings.ReplaceAll(text, angleToken, tag)
		replaced = true
	}
	quoted := regexp.QuoteMeta(cleanName)
	tailGuard := ""
	if last := cleanName[len(cleanName)-1]; (last >= 'a' && last <= 'z') || (last >= 'A' && last <= 'Z') || (last >= '0' && last <= '9') || last == '_' {
		tailGuard = `\b`
	}
	re, err := regexp.Compile(`(^|[^\w./-])@` + quoted + tailGuard)
	if err != nil {
		return text, replaced
	}
	if re.MatchString(text) {
		safeTag := strings.ReplaceAll(tag, "$", "$$")
		text = re.ReplaceAllString(text, "${1}"+safeTag)
		replaced = true
	}
	return text, replaced
}

// applyReplyMentions injects resolved native Feishu @ tags into text for either
// Card 2.0 markdown_card (<at id="ou_example_owner"></at>) or text (<at user_id="ou_example_owner">Name</at>).
// When text already contains @Name or @<Name>, replaces in-place to avoid double mentioning;
// otherwise prepends unresolved-in-body tags cleanly at the top.
func applyReplyMentions(text, format string, mentions []oncallReplyMention) string {
	if len(mentions) == 0 {
		return text
	}
	out := text
	handled := make([]bool, len(mentions))
	tags := make([]string, len(mentions))
	for i, m := range mentions {
		tags[i] = formatReplyMentionTag(m, format)
		if tags[i] == "" {
			handled[i] = true
			continue
		}
		if format == "text" {
			if strings.Contains(out, fmt.Sprintf(`user_id="%s"`, m.OpenID)) || strings.Contains(out, fmt.Sprintf(`user_id='%s'`, m.OpenID)) {
				handled[i] = true
			}
		} else {
			if strings.Contains(out, fmt.Sprintf(`id="%s"`, m.OpenID)) || strings.Contains(out, fmt.Sprintf(`id='%s'`, m.OpenID)) {
				handled[i] = true
			}
		}
	}

	// Replace inline @Name / @<Name> longest-name-first so shorter prefixes do not split longer names.
	order := make([]int, 0, len(mentions))
	for i := range mentions {
		if !handled[i] && strings.TrimSpace(mentions[i].Name) != "" {
			order = append(order, i)
		}
	}
	sort.SliceStable(order, func(a, b int) bool {
		return len(mentions[order[a]].Name) > len(mentions[order[b]].Name)
	})
	for _, idx := range order {
		if next, ok := replaceInlineMentionByName(out, mentions[idx].Name, tags[idx]); ok {
			out = next
			handled[idx] = true
		}
	}

	prepend := make([]string, 0, len(mentions))
	for i := range mentions {
		if !handled[i] && tags[i] != "" {
			prepend = append(prepend, tags[i])
		}
	}
	if len(prepend) == 0 {
		return out
	}
	prefix := strings.Join(prepend, " ")
	trimmed := strings.TrimLeft(out, " \t")
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ">") ||
		strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") ||
		strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, "```") {
		return prefix + "\n\n" + out
	}
	return prefix + " " + out
}

func splitTableCells(line string) []string {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "|")
	t = strings.TrimSuffix(t, "|")
	parts := strings.Split(t, "|")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

func isMarkdownTableRow(line string) bool {
	t := strings.TrimSpace(line)
	return strings.Contains(t, "|") && len(splitTableCells(t)) >= 2
}

// A closing fence must match the opening marker and be at least as long.
func nextCardFence(active, line string) string {
	trimmed := strings.TrimSpace(line)
	marker := cardFenceRe.FindString(trimmed)
	if active == "" {
		return marker
	}
	if strings.HasPrefix(marker, active) && marker == trimmed {
		return ""
	}
	return active
}

// Table expansion can move a fence past the limit. Inspect the final prefix
// and reserve room for its closing delimiter before clipping the body.
func boundCardMarkdown(body string) string {
	runes := []rune(strings.TrimSpace(body))
	if len(runes) > lightReplyMaxLen {
		runes = runes[:lightReplyMaxLen]
		runes[len(runes)-1] = '…'
	}
	active := ""
	start, pos := 0, 0
	for _, line := range splitCardLines(string(runes)) {
		if active == "" {
			start = pos
		}
		active = nextCardFence(active, line)
		pos += utf8.RuneCountInString(line) + 1
	}
	if active == "" {
		return string(runes)
	}
	limit := lightReplyMaxLen - 1 - len(active)
	if len(runes) > limit {
		// A partially clipped opener must not turn into a new unmatched fence.
		if limit <= start || !strings.HasPrefix(strings.TrimSpace(string(runes[start:limit-1])), active) {
			return strings.TrimSpace(string(runes[:start])) + "…"
		}
		runes = runes[:limit]
		runes[len(runes)-1] = '…'
	}
	return string(runes) + "\n" + active
}

// guardCardMarkdown ensures Markdown stays safe for Feishu Card 2.0 rendering
// (preventing failures from excessive or oversized tables, unclosed code fences,
// <ONCALL_META> leakage, or <at user_id="all"> injection).
func guardCardMarkdown(md string) string {
	clean := sanitizeReplyText(md, lightReplyMaxLen)
	if clean == "" {
		return ""
	}
	lines := splitCardLines(clean)
	out := make([]string, 0, len(lines)+2)
	activeFence := ""
	tableCount := 0

	for i := 0; i < len(lines); {
		inFence := activeFence != ""
		activeFence = nextCardFence(activeFence, lines[i])
		if inFence || activeFence != "" {
			out = append(out, lines[i])
			i++
			continue
		}
		// Detect Markdown table block: header row + separator row.
		if i+1 < len(lines) && isMarkdownTableRow(lines[i]) && cardTableSepRe.MatchString(lines[i+1]) {
			headerCells := splitTableCells(lines[i])
			j := i + 2
			for j < len(lines) && strings.TrimSpace(lines[j]) != "" && isMarkdownTableRow(lines[j]) {
				j++
			}
			tableCount++
			if tableCount <= maxCardTables && len(headerCells) <= maxCardTableCols {
				out = append(out, lines[i:j]...)
			} else {
				// Degrade excess/wide tables into bullet lines to meet Card 2.0 limits.
				for _, rowLine := range lines[i+2 : j] {
					cells := splitTableCells(rowLine)
					pairs := make([]string, 0, len(cells))
					for idx, val := range cells {
						if val == "" {
							continue
						}
						if idx < len(headerCells) && headerCells[idx] != "" {
							pairs = append(pairs, headerCells[idx]+": "+val)
						} else {
							pairs = append(pairs, val)
						}
					}
					if len(pairs) > 0 {
						out = append(out, "- "+strings.Join(pairs, " ｜ "))
					}
				}
			}
			i = j
			continue
		}
		out = append(out, lines[i])
		i++
	}
	return boundCardMarkdown(strings.Join(out, "\n"))
}

func buildLightReplyCard(title, bodyMD string) map[string]any {
	cleanTitle := strings.TrimSpace(sanitizeReplyText(title, 80))
	summaryText := cleanTitle
	if summaryText == "" {
		summaryText = truncateCardText(bodyMD, 60)
	}
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"width_mode":   "default",
			"update_multi": true,
			"summary":      map[string]any{"content": summaryText},
		},
		"body": map[string]any{
			"direction":        "vertical",
			"padding":          "10px 12px 10px 12px",
			"vertical_spacing": "8px",
			"elements": []map[string]any{
				{
					"tag":     "markdown",
					"content": bodyMD,
				},
			},
		},
	}
	if cleanTitle != "" {
		card["header"] = map[string]any{
			"template": "blue",
			"title": map[string]any{
				"tag":     "plain_text",
				"content": cleanTitle,
			},
		}
	}
	return card
}

func sanitizeFeishuMarkdown(md string) string {
	cleaned := strings.TrimSpace(md)
	runes := []rune(cleaned)
	if len(runes) <= 7500 {
		return cleaned
	}
	return string(runes[:7400]) + cardText("\n\n> *（输出较长已截断，完整归档见公共档案库）*")
}

type cardLineMeta struct {
	text             string
	inCodeFence      bool
	isHeading23      bool
	isCoreConclusion bool
	isHr             bool
}

func analyzeCardLines(lines []string) []cardLineMeta {
	activeFence := ""
	meta := make([]cardLineMeta, len(lines))
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		inFence := activeFence != ""
		activeFence = nextCardFence(activeFence, line)
		if inFence || activeFence != "" {
			meta[i] = cardLineMeta{text: line, inCodeFence: true}
			continue
		}
		isH23 := cardHeading23Re.MatchString(trimmed)
		isCore := isH23 && cardCoreConclusionRe.MatchString(trimmed)
		isHr := !isH23 && cardHRLineRe.MatchString(trimmed)
		meta[i] = cardLineMeta{
			text:             line,
			inCodeFence:      false,
			isHeading23:      isH23,
			isCoreConclusion: isCore,
			isHr:             isHr,
		}
	}
	return meta
}

func trimEdgeSeparators(lines []string, edge string) []string {
	res := append([]string(nil), lines...)
	if edge == "start" {
		for len(res) > 0 {
			t := strings.TrimSpace(res[0])
			if t == "" || cardHRLineRe.MatchString(t) {
				res = res[1:]
			} else {
				break
			}
		}
	} else {
		for len(res) > 0 {
			t := strings.TrimSpace(res[len(res)-1])
			if t == "" || cardHRLineRe.MatchString(t) {
				res = res[:len(res)-1]
			} else {
				break
			}
		}
	}
	return res
}

func hasAnyNonBlank(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return true
		}
	}
	return false
}

func splitCardLines(text string) []string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	return strings.Split(normalized, "\n")
}

func splitTextAtBoundary(text string, targetChars int) (head string, tail string) {
	trimmed := strings.TrimSpace(text)
	runes := []rune(trimmed)
	if len(runes) <= targetChars {
		return trimmed, ""
	}

	lines := splitCardLines(trimmed)
	meta := analyzeCardLines(lines)

	bestParaBreak := -1
	bestLineBreak := -1
	accLen := 0
	for i := 0; i < len(lines)-1; i++ {
		accLen += utf8.RuneCountInString(lines[i])
		if i > 0 {
			accLen++
		}
		if accLen > targetChars {
			break
		}
		if !meta[i].inCodeFence && !meta[i+1].inCodeFence {
			if hasAnyNonBlank(lines[:i+1]) && hasAnyNonBlank(lines[i+1:]) {
				bestLineBreak = i + 1
				if strings.TrimSpace(lines[i+1]) == "" || strings.TrimSpace(lines[i]) == "" {
					bestParaBreak = i + 1
				}
			}
		}
	}

	chosenLine := bestLineBreak
	if bestParaBreak != -1 {
		chosenLine = bestParaBreak
	}
	if chosenLine != -1 {
		h := strings.TrimSpace(strings.Join(lines[:chosenLine], "\n"))
		t := strings.TrimSpace(strings.Join(lines[chosenLine:], "\n"))
		if h != "" && t != "" {
			return h, t
		}
	}

	// A hard cut in a fenced block would leave both card elements malformed.
	for _, m := range meta {
		if m.inCodeFence {
			return trimmed, ""
		}
	}
	// Fallback for a single huge paragraph/line: prefer sentence punctuation
	windowStr := string(runes[:targetChars])
	minPos := int(math.Floor(float64(targetChars) * 0.3))
	punctRuneEnd := -1
	for _, ch := range []string{"。", "；", "！", "？", "; ", ". "} {
		if byteIdx := strings.LastIndex(windowStr, ch); byteIdx >= 0 {
			runeIdx := utf8.RuneCountInString(windowStr[:byteIdx])
			endRune := runeIdx + utf8.RuneCountInString(ch)
			if runeIdx >= minPos && endRune > punctRuneEnd {
				punctRuneEnd = endRune
			}
		}
	}
	if punctRuneEnd > 0 && punctRuneEnd < len(runes) {
		h := strings.TrimSpace(string(runes[:punctRuneEnd]))
		t := strings.TrimSpace(string(runes[punctRuneEnd:]))
		if h != "" && t != "" {
			return h, t
		}
	}

	return strings.TrimSpace(string(runes[:targetChars])), strings.TrimSpace(string(runes[targetChars:]))
}

func countNonWhitespaceRunes(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

func splitDiagnosisSummaryAndDetails(markdown string, c oncallCase) (string, string) {
	clean := sanitizeFeishuMarkdown(markdown)
	if clean == "" {
		return "", ""
	}
	cleanLen := utf8.RuneCountInString(clean)
	lines := splitCardLines(clean)
	meta := analyzeCardLines(lines)

	hasTable := false
	hasHeading := false
	hasHr := false
	coreIdx := -1
	firstHeadingIdx := -1
	firstHrIdx := -1

	for i, m := range meta {
		if !m.inCodeFence && cardTableSepRe.MatchString(m.text) {
			hasTable = true
		}
		if m.isHeading23 {
			hasHeading = true
			if firstHeadingIdx == -1 {
				firstHeadingIdx = i
			}
		}
		if m.isCoreConclusion && coreIdx == -1 {
			coreIdx = i
		}
		if m.isHr {
			hasHr = true
			if firstHrIdx == -1 {
				firstHrIdx = i
			}
		}
	}

	if cleanLen <= shortReplyMaxLen && !hasTable && !hasHeading && !hasHr {
		return clean, ""
	}

	summary := ""
	details := ""

	if coreIdx != -1 && coreIdx == firstHeadingIdx {
		splitIdx := -1
		for i := coreIdx + 1; i < len(meta); i++ {
			if meta[i].isHr || meta[i].isHeading23 {
				splitIdx = i
				break
			}
		}
		if splitIdx != -1 {
			summary = strings.TrimSpace(strings.Join(trimEdgeSeparators(lines[:splitIdx], "end"), "\n"))
			details = strings.TrimSpace(strings.Join(trimEdgeSeparators(lines[splitIdx:], "start"), "\n"))
		}
	} else if hasHeading || hasHr {
		hasContentBeforeFirstHr := firstHrIdx != -1 && hasAnyNonBlank(lines[:firstHrIdx])
		if hasContentBeforeFirstHr && (firstHeadingIdx == -1 || firstHrIdx < firstHeadingIdx) {
			summary = strings.TrimSpace(strings.Join(trimEdgeSeparators(lines[:firstHrIdx], "end"), "\n"))
			details = strings.TrimSpace(strings.Join(trimEdgeSeparators(lines[firstHrIdx+1:], "start"), "\n"))
		} else if firstHeadingIdx != -1 {
			splitIdx := -1
			for i := firstHeadingIdx + 1; i < len(meta); i++ {
				if meta[i].isHr || meta[i].isHeading23 {
					splitIdx = i
					break
				}
			}
			if splitIdx != -1 {
				summary = strings.TrimSpace(strings.Join(trimEdgeSeparators(lines[:splitIdx], "end"), "\n"))
				details = strings.TrimSpace(strings.Join(trimEdgeSeparators(lines[splitIdx:], "start"), "\n"))
			}
		} else if hasContentBeforeFirstHr {
			summary = strings.TrimSpace(strings.Join(trimEdgeSeparators(lines[:firstHrIdx], "end"), "\n"))
			details = strings.TrimSpace(strings.Join(trimEdgeSeparators(lines[firstHrIdx+1:], "start"), "\n"))
		}
	}

	if details == "" {
		if cleanLen <= shortReplyMaxLen {
			return clean, ""
		}
		rootCause := strings.TrimSpace(c.RootCause)
		if rootCause != "" {
			parts := []string{cardText("**核心结论**：") + rootCause}
			if rec := strings.TrimSpace(c.RecommendedAction); rec != "" {
				parts = append(parts, cardText("**建议动作**：")+rec)
			}
			// The synthesized summary comes from metadata, outside the guarded body.
			summary = guardCardMarkdown(strings.Join(parts, "\n\n"))
			details = clean
		} else {
			summary, details = splitTextAtBoundary(clean, plainLongTarget)
		}
	}

	if utf8.RuneCountInString(summary) > summaryHardLimit {
		head, tail := splitTextAtBoundary(summary, summaryTrimTarget)
		if head != "" && tail != "" {
			summary = head
			if details != "" {
				details = tail + "\n\n" + details
			} else {
				details = tail
			}
		}
	}

	if countNonWhitespaceRunes(details) < minDetailsNonWS {
		return clean, ""
	}
	return summary, details
}

func headerTemplateForCase(c oncallCase) string {
	if c.Status == "closed" || c.Status == "verified" {
		return "green"
	}
	if c.Status == "needs_correction" {
		return "yellow"
	}
	if c.Severity == "P0" {
		return "red"
	}
	if c.Severity == "P1" {
		return "orange"
	}
	return "blue"
}

func statusBadgeText(c oncallCase) string {
	switch c.Status {
	case "clarification":
		return cardText("待补充信息")
	case "verified":
		return cardText("已验证准确")
	case "needs_correction":
		return cardText("待纠偏补充")
	case "closed":
		return cardText("已闭环")
	case "investigating":
		return cardText("排查中")
	default:
		return cardText("已首诊")
	}
}

func truncateCardText(text string, max int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	return truncRunes(clean, max)
}

type liveInvestigationCardInput struct {
	CaseSeq          int
	CaseTitle        string
	Severity         string
	State            string // "running" | "failed"
	ElapsedSec       float64
	LastHeartbeatSec float64
	CurrentAction    string
	RecentSteps      []string
	ErrorReason      string
}

func buildLiveInvestigationCard(opts liveInvestigationCardInput) map[string]any {
	sec := int(math.Round(opts.ElapsedSec))
	if sec < 0 {
		sec = 0
	}
	durStr := fmt.Sprintf("%ds", sec)
	if sec >= 60 {
		durStr = fmt.Sprintf("%dm%ds", sec/60, sec%60)
	}
	isRunning := opts.State != "failed"
	template := "red"
	titleText := fmt.Sprintf(cardText("⚠️ 诊断助手排查中断 · 耗时 %s"), durStr)
	tagText := cardText("异常")
	if isRunning {
		template = "blue"
		titleText = fmt.Sprintf(cardText("🔍 诊断助手正在排查 · 已耗时 %s"), durStr)
		tagText = cardText("进程活跃")
	}

	lines := make([]string, 0, 4)
	if isRunning {
		action := nonEmpty(opts.CurrentAction, cardText("正在读取上下文与排查取证…"))
		lines = append(lines, cardText("**当前动作**：")+truncateCardText(action, 110))
		if len(opts.RecentSteps) > 0 {
			steps := opts.RecentSteps
			if len(steps) > 3 {
				steps = steps[len(steps)-3:]
			}
			sb := make([]string, 0, len(steps))
			for _, st := range steps {
				sb = append(sb, "- "+truncateCardText(st, 92))
			}
			lines = append(lines, cardText("**最近取证**：\n")+strings.Join(sb, "\n"))
		}
		hb := int(math.Round(opts.LastHeartbeatSec))
		if hb < 0 {
			hb = 0
		}
		if hb >= 40 {
			lines = append(lines, fmt.Sprintf(cardText("🟢 进程运行正常 · 深度思考/等待外部查询返回（最近活动 %ds 前）"), hb))
		} else {
			lines = append(lines, fmt.Sprintf(cardText("🟢 进程活跃 · 最近活动 %ds 前"), hb))
		}
	} else {
		reason := nonEmpty(opts.ErrorReason, cardText("排查执行异常或超时"))
		lines = append(lines, cardText("**中断原因**：")+truncateCardText(reason, 180))
	}

	footerParts := []string{
		fmt.Sprintf("Case #%d", opts.CaseSeq),
		nonEmpty(opts.Severity, "P1"),
	}
	if strings.TrimSpace(opts.CaseTitle) != "" {
		footerParts = append(footerParts, truncateCardText(opts.CaseTitle, 32))
	}
	footerMeta := strings.Join(footerParts, " · ")

	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"update_multi": true,
			"width_mode":   "compact",
			"summary":      map[string]any{"content": titleText},
		},
		"header": map[string]any{
			"template": template,
			"title":    map[string]any{"tag": "plain_text", "content": titleText},
			"text_tag_list": []map[string]any{
				{
					"tag":   "text_tag",
					"text":  map[string]any{"tag": "plain_text", "content": tagText},
					"color": template,
				},
			},
		},
		"body": map[string]any{
			"direction":        "vertical",
			"padding":          "10px 12px 10px 12px",
			"vertical_spacing": "6px",
			"elements": []map[string]any{
				{
					"tag":     "markdown",
					"content": strings.Join(lines, "\n\n"),
				},
				{
					"tag":     "markdown",
					"content": fmt.Sprintf(cardText("<font color='grey'>%s ｜ 只读取证中，完成后将在本卡片原位更新为诊断结论</font>"), footerMeta),
				},
			},
		},
	}
}

func buildDiagnosisCard(c oncallCase, replyMarkdown string, durationMs int64, runID ...string) map[string]any {
	replyMarkdown = guardCardMarkdown(replyMarkdown)
	callback := func(action string) map[string]any {
		value := map[string]any{"action": action, "case_id": c.ID}
		if len(runID) != 0 && runID[0] != "" {
			value["run_id"] = runID[0]
		}
		return map[string]any{"type": "callback", "value": value}
	}
	sec := 0
	if durationMs > 0 {
		sec = int(math.Round(float64(durationMs) / 1000.0))
		if sec < 1 {
			sec = 1
		}
	}
	service := strings.TrimSpace(c.Service)
	metaParts := []string{
		fmt.Sprintf("Case #%d", c.Seq),
		c.Severity,
		statusBadgeText(c),
	}
	if service != "" {
		metaParts = append(metaParts, service)
	}
	if strings.TrimSpace(c.Region) != "" {
		metaParts = append(metaParts, strings.TrimSpace(c.Region))
	}
	if sec > 0 {
		metaParts = append(metaParts, fmt.Sprintf(cardText("耗时 %ds"), sec))
	}
	if c.NeedsCodeChange {
		metaParts = append(metaParts, cardText("建议研发介入代码/配置变更"))
	}

	feedbackSummary := ""
	if c.FeedbackUp > 0 || c.FeedbackDown > 0 {
		feedbackSummary = fmt.Sprintf(cardText(" ｜ 反馈：👍 %d · 👎 %d"), c.FeedbackUp, c.FeedbackDown)
	}

	summary, details := splitDiagnosisSummaryAndDetails(replyMarkdown, c)
	elements := []map[string]any{
		{
			"tag":     "markdown",
			"content": summary,
		},
	}

	if details != "" {
		elements = append(elements, map[string]any{
			"tag":      "collapsible_panel",
			"expanded": false,
			"padding":  "8px 12px 10px 12px",
			"border": map[string]any{
				"color":         "grey-200",
				"corner_radius": "6px",
			},
			"header": map[string]any{
				"title": map[string]any{
					"tag":     "plain_text",
					"content": cardText("📋 展开查看详细排查证据与明细"),
				},
				"background_color": "grey-100",
				"width":            "fill",
				"vertical_align":   "center",
			},
			"elements": []map[string]any{
				{
					"tag":     "markdown",
					"content": details,
				},
			},
		})
	}

	upLabel := cardText("👍 准确")
	if c.FeedbackUp > 0 {
		upLabel = fmt.Sprintf(cardText("👍 准确 (%d)"), c.FeedbackUp)
	}
	upType := "default"
	if c.Status == "verified" {
		upType = "primary"
	}
	downLabel := cardText("👎 纠偏")
	if c.FeedbackDown > 0 {
		downLabel = fmt.Sprintf(cardText("👎 纠偏 (%d)"), c.FeedbackDown)
	}
	downType := "default"
	if c.Status == "needs_correction" {
		downType = "danger"
	}
	closeLabel := cardText("✅ 标记闭环")
	if c.Status == "closed" {
		closeLabel = cardText("✅ 已闭环")
	}

	elements = append(elements,
		map[string]any{"tag": "hr"},
		map[string]any{
			"tag":                "column_set",
			"flex_mode":          "none",
			"horizontal_spacing": "small",
			"columns": []map[string]any{
				{
					"tag":   "column",
					"width": "auto",
					"elements": []map[string]any{
						{
							"tag":  "button",
							"text": map[string]any{"tag": "plain_text", "content": upLabel},
							"type": upType,
							"size": "small",
							"behaviors": []map[string]any{
								callback("feedback_up"),
							},
						},
					},
				},
				{
					"tag":   "column",
					"width": "auto",
					"elements": []map[string]any{
						{
							"tag":  "button",
							"text": map[string]any{"tag": "plain_text", "content": downLabel},
							"type": downType,
							"size": "small",
							"behaviors": []map[string]any{
								callback("feedback_down"),
							},
						},
					},
				},
				{
					"tag":   "column",
					"width": "auto",
					"elements": []map[string]any{
						{
							"tag":      "button",
							"text":     map[string]any{"tag": "plain_text", "content": closeLabel},
							"type":     "default",
							"size":     "small",
							"disabled": c.Status == "closed",
							"behaviors": []map[string]any{
								callback("close_case"),
							},
						},
					},
				},
			},
		},
		map[string]any{
			"tag":     "markdown",
			"content": fmt.Sprintf(cardText("<font color='grey'>🔍 诊断助手（只读取证 · 公共记忆已同步）｜ %s%s ｜ 话题内回复或 @我 可继续追查</font>"), strings.Join(metaParts, " · "), feedbackSummary),
		},
	)

	cardTitle := fmt.Sprintf(cardText("🔍 诊断助手 · %s"), nonEmpty(c.Title, fmt.Sprintf("Case #%d", c.Seq)))
	subtitleParts := []string{c.Severity, statusBadgeText(c)}
	if service != "" {
		subtitleParts = append(subtitleParts, service)
	}
	if strings.TrimSpace(c.Region) != "" {
		subtitleParts = append(subtitleParts, strings.TrimSpace(c.Region))
	}

	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"width_mode":   "default",
			"update_multi": true,
			"summary":      map[string]any{"content": cardTitle},
		},
		"header": map[string]any{
			"template": headerTemplateForCase(c),
			"title": map[string]any{
				"tag":     "plain_text",
				"content": cardTitle,
			},
			"subtitle": map[string]any{
				"tag":     "plain_text",
				"content": strings.Join(subtitleParts, " · "),
			},
		},
		"body": map[string]any{
			"direction":        "vertical",
			"padding":          "12px 12px 14px 12px",
			"vertical_spacing": "10px",
			"elements":         elements,
		},
	}
}

func buildWelcomeCard(botName string) map[string]any {
	name := nonEmpty(botName, cardText("诊断助手"))
	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"width_mode":   "default",
			"update_multi": true,
		},
		"header": map[string]any{
			"template": "blue",
			"title":    map[string]any{"tag": "plain_text", "content": fmt.Sprintf(cardText("🔍 %s已就位"), name)},
		},
		"body": map[string]any{
			"direction":        "vertical",
			"padding":          "12px 12px 14px 12px",
			"vertical_spacing": "8px",
			"elements": []map[string]any{
				{
					"tag":     "markdown",
					"content": cardText("你好，我是团队的**值班诊断助手**。在群里 @ 我并描述问题，附上发生时间、业务标识或 LogID。我会只读排查，并在卡片中更新进度和结论。"),
				},
			},
		},
	}
}

func buildCorrectionPromptCard(caseSeq int) map[string]any {
	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{"wide_screen_mode": true},
		"header": map[string]any{
			"template": "yellow",
			"title":    map[string]any{"tag": "plain_text", "content": fmt.Sprintf(cardText("📝 请补充 Case #%d 纠偏线索"), caseSeq)},
		},
		"body": map[string]any{
			"elements": []map[string]any{
				{
					"tag":     "markdown",
					"content": cardText("感谢反馈！请直接**回复本条消息**告诉我正确根因或补充线索，我会自动修正结论并沉淀到公共排障坑点库。"),
				},
			},
		},
	}
}
