package proposalbrief

// Decision Brief engine migrated from server/internal/outboundcompose/doc_brief.go.
//
// The extension keeps the deterministic core of the loop: eligibility, bounded
// excerpt construction, prompt rendering, one hub.ModelComplete call, strict
// post-guards and marker/envelope assembly. It deliberately does NOT copy the
// Core circuit breaker, scoped dedup map, telemetry sink or visiblewrite airlock:
// the hub re-runs its authoritative visible-write validation before adopting any
// candidate, and the extension's process-local ledger is already the bounded
// anonymous dedup state. A missing model, a provider error or a rejected
// candidate all fail open: the deterministic precheck annotations and guard codes
// are still returned and no call is ever blocked.

import (
	"context"
	"html"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// docBriefMarker is the idempotency sentinel prepended above a generated brief.
	docBriefMarker = "<!-- persona:decision-brief -->"

	docBriefMaxTokens     = 1200
	docBriefMaxInputRunes = 12000
	docBriefMaxAskRunes   = 500
	docBriefMinRunes      = 300
	docBriefMaxRunes      = 1150
	// docBriefMinEnvelopeOverhead is the smallest rune overhead added around a
	// body when assembling a valid enveloped brief:
	//   docBriefMarker + "\n" + <docBriefMinRunes> + "\n\n---\n\n"
	docBriefMinEnvelopeOverhead = len(docBriefMarker) + 1 + docBriefMinRunes + len("\n\n---\n\n")
	// docBriefTemperature matches Core's DefaultTemperature for the brief loop.
	docBriefTemperature = 0.3
	docBriefTimeout     = 30 * time.Second
)

// modelCompleter is the narrow model seam. *ext.Hub satisfies it; tests inject
// a fake. A nil completer means the extension runs without a configured model.
type modelCompleter interface {
	ModelComplete(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error)
}

// composeOutcome is the engine's result. finalText is the assembled envelope
// (marker + brief + separator + untouched body); it is empty when no brief was
// produced.
type composeOutcome struct {
	finalText  string
	briefText  string
	model      string
	guardCodes []string
	composed   bool
}

type documentBriefEngine struct {
	drain    ext.DrainGate
	mu       sync.RWMutex
	complete modelCompleter
}

func newDocumentBriefEngine(complete modelCompleter) *documentBriefEngine {
	e := &documentBriefEngine{}
	e.setCompleter(complete)
	return e
}

// setHub publishes the hub completer safely, converting a nil *ext.Hub into an
// untyped nil interface so compose never dereferences a typed-nil receiver.
func (e *documentBriefEngine) setHub(hub *ext.Hub) {
	if hub == nil {
		e.setCompleter(nil)
		return
	}
	e.setCompleter(hub)
}

func (e *documentBriefEngine) setCompleter(complete modelCompleter) {
	if e == nil {
		return
	}
	if hub, ok := complete.(*ext.Hub); ok && hub == nil {
		complete = nil
	}
	e.mu.Lock()
	e.complete = complete
	e.mu.Unlock()
}

func (e *documentBriefEngine) completer() modelCompleter {
	if e == nil {
		return nil
	}
	e.mu.RLock()
	complete := e.complete
	e.mu.RUnlock()
	return complete
}

// effectiveBriefTimeout bounds the model call to the tighter of ctx's remaining
// deadline and docBriefTimeout, returning ok=false when ctx is already done.
func effectiveBriefTimeout(ctx context.Context) (budget time.Duration, timeoutSec int, ok bool) {
	if ctx.Err() != nil {
		return 0, 0, false
	}
	budget = docBriefTimeout
	if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
		rem := time.Until(deadline)
		if rem <= 0 {
			return 0, 0, false
		}
		if rem < budget {
			budget = rem
		}
	}
	timeoutSec = int((budget + time.Second - 1) / time.Second)
	maxSec := int(docBriefTimeout / time.Second)
	if timeoutSec < 1 {
		timeoutSec = 1
	}
	if timeoutSec > maxSec {
		timeoutSec = maxSec
	}
	return budget, timeoutSec, true
}

// compose runs the single-pass Decision Brief loop. It never returns an error:
// every model/guard failure degrades to an empty candidate so Prepare can still
// answer with deterministic findings.
func (e *documentBriefEngine) compose(
	ctx context.Context,
	p wire.OutboundPrepareParams,
	body string,
	report DocPrecheckReport,
) composeOutcome {
	complete := e.completer()
	if complete == nil {
		return composeOutcome{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	budget, timeoutSec, ok := effectiveBriefTimeout(ctx)
	if !ok {
		return composeOutcome{}
	}
	if eligible, _ := briefGenerationEligible(p, body); !eligible {
		return composeOutcome{}
	}

	finish, ok := e.drain.Begin()
	if !ok {
		return composeOutcome{}
	}
	defer finish()
	if ctx.Err() != nil {
		return composeOutcome{}
	}

	excerpt, truncated := BuildDocBriefExcerpt(body, docBriefMaxInputRunes)
	title := extractDocFirstHeadingTitle(body)
	ask := sanitizeText(p.Ask, docBriefMaxAskRunes)
	executive := briefExecutiveRegister(p.Audience)
	system := renderDocBriefSystem(docBriefSystem{
		Executive:              executive,
		HasPrecheckConstraints: report.HasFindings(),
	})
	user := renderDocBriefInput(docBriefInput{
		AudienceRegister:    briefRegisterName(executive),
		DocTitle:            sanitizeText(title, 120),
		Ask:                 ask,
		Truncated:           truncated,
		FlaggedBareIDs:      report.FlaggedBareIDs(),
		UndefinedCodenames:  report.UndefinedCodenames(),
		HasMissingRationale: report.MissingRationaleCount() > 0,
		StaleAgentDoc:       report.StaleAgentDoc(),
		DocExcerpt:          excerpt,
	})

	temp := docBriefTemperature
	callCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	resp, err := complete.ModelComplete(callCtx, wire.ModelCompleteParams{
		System:         system,
		Messages:       []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: user}},
		MaxTokens:      docBriefMaxTokens,
		Temperature:    &temp,
		TimeoutSeconds: timeoutSec,
		Label:          "proposal_brief",
	})
	if err != nil {
		return composeOutcome{}
	}
	candidate := strings.TrimSpace(normalizeLF(resp.Text))
	if candidate == "" {
		return composeOutcome{model: resp.Model}
	}

	guardCodes := validateBriefCandidate(body, title, ask, candidate, report)
	if len(guardCodes) > 0 {
		return composeOutcome{model: resp.Model, guardCodes: guardCodes}
	}

	finalText := docBriefMarker + "\n" + candidate + "\n\n---\n\n" + strings.TrimSpace(body)
	return composeOutcome{
		finalText: finalText,
		briefText: candidate,
		model:     resp.Model,
		composed:  true,
	}
}

// briefGenerationEligible is the wire-adapted form of Core's
// CheckDocBriefEligibility. The neutral contract carries no operation and the
// extension is already scoped to surface=document, so a document prepare is
// treated as a full-draft/new document. Decision-oriented intents map to Core's
// proposal_review gate; owner-private scope and verbatim requests stay closed.
func briefGenerationEligible(p wire.OutboundPrepareParams, body string) (bool, string) {
	switch strings.ToLower(strings.TrimSpace(p.Purpose)) {
	case "review", "signoff", "proposal_review":
	default:
		return false, "non_decision_review_purpose"
	}
	if strings.EqualFold(strings.TrimSpace(p.PrivacyScope), "owner_private") {
		return false, "owner_private_scope"
	}
	if hasVerbatimSignal(p.Ask) {
		return false, "verbatim_requested"
	}
	trimmed := strings.TrimSpace(normalizeLF(body))
	if trimmed == "" {
		return false, "empty_doc"
	}
	if utf8.RuneCountInString(strings.TrimSpace(body))+docBriefMinEnvelopeOverhead > wirePrepareTextMaxRunes {
		return false, "body_exceeds_envelope_budget"
	}
	if isRawCodeOrLogDoc(trimmed) {
		return false, "raw_code_block"
	}
	if isTableDominatedDoc(trimmed) {
		return false, "table_dominated"
	}
	if hasExistingDecisionBrief(trimmed) {
		return false, "already_has_decision_brief"
	}
	return true, ""
}

// briefExecutiveRegister maps the neutral audience vocabulary onto the prompt
// register. An empty audience keeps Core's executive default; explicit
// engineering audiences select the technical register.
func briefExecutiveRegister(audience string) bool {
	low := asciiLower(strings.TrimSpace(audience))
	if low == "" {
		return true
	}
	for _, kw := range []string{"engineer", "engineering", "technical", "developer", "dev", "staff"} {
		if hasASCIIWord(low, kw) {
			return false
		}
	}
	return true
}

func briefRegisterName(executive bool) string {
	if executive {
		return "executive"
	}
	return "technical"
}

// BuildDocBriefExcerpt builds a deterministic bounded excerpt (<= maxRunes) from
// opening prose, the heading outline, decision sections and closing text.
func BuildDocBriefExcerpt(rawBody string, maxRunes int) (excerpt string, truncated bool) {
	if maxRunes <= 0 {
		maxRunes = docBriefMaxInputRunes
	}
	norm := normalizeLF(rawBody)
	if utf8.RuneCountInString(norm) <= maxRunes {
		return norm, false
	}
	openBudget := maxRunes * 40 / 100
	headingsBudget := maxRunes * 15 / 100
	decisionBudget := maxRunes * 30 / 100
	closeBudget := maxRunes - openBudget - headingsBudget - decisionBudget
	if closeBudget < 200 {
		closeBudget = 200
	}

	opening := clipPrefixRunes(norm, openBudget)
	headings := clipPrefixRunes(extractDocHeadingsOutline(norm), headingsBudget)
	decisions := clipPrefixRunes(extractDocDecisionSections(norm), decisionBudget)
	closing := clipSuffixRunes(norm, closeBudget)

	var parts []string
	parts = append(parts, strings.TrimSpace(opening))
	if strings.TrimSpace(headings) != "" {
		parts = append(parts, "[... section outline ...]\n"+strings.TrimSpace(headings))
	}
	if strings.TrimSpace(decisions) != "" {
		parts = append(parts, "[... decision sections ...]\n"+strings.TrimSpace(decisions))
	}
	if strings.TrimSpace(closing) != "" {
		parts = append(parts, "[... closing ...]\n"+strings.TrimSpace(closing))
	}
	joined := strings.Join(parts, "\n\n")
	if utf8.RuneCountInString(joined) > maxRunes {
		joined = clipPrefixRunes(joined, maxRunes)
	}
	return joined, true
}

func extractDocHeadingsOutline(norm string) string {
	lines := strings.Split(norm, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		out       []string
	)
	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, isH := parseMarkdownHeading(line); isH && level <= 4 && title != "" {
			out = append(out, strings.Repeat("#", level)+" "+title)
		}
	}
	return strings.Join(out, "\n")
}

func extractDocDecisionSections(norm string) string {
	lines := strings.Split(norm, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		inSec     bool
		secLevel  int
		out       []string
	)
	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, isH := parseMarkdownHeading(line); isH {
			if inSec && level <= secLevel {
				inSec = false
			}
			if isDecisionHeading(title) {
				inSec = true
				secLevel = level
				out = append(out, line)
			}
			continue
		}
		if inSec {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func clipSuffixRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	total := utf8.RuneCountInString(s)
	if total <= maxRunes {
		return s
	}
	skip := total - maxRunes
	seen := 0
	for i := range s {
		if seen == skip {
			return s[i:]
		}
		seen++
	}
	return ""
}

// isRawCodeOrLogDoc reports an essentially code/log document. Illustrative
// fenced snippets inside a proposal stay eligible.
func isRawCodeOrLogDoc(trimmed string) bool {
	lines := strings.Split(trimmed, "\n")
	if len(lines) == 0 {
		return false
	}
	if ch, n, ok := parseFenceLine(lines[0]); ok {
		closedAt := -1
		for i := 1; i < len(lines); i++ {
			if c2, n2, ok2 := parseFenceLine(lines[i]); ok2 && c2 == ch && n2 >= n &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(lines[i], " \t"), string(c2))) == "" {
				closedAt = i
				break
			}
		}
		if closedAt == -1 || closedAt == len(lines)-1 {
			return true
		}
	}
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		nonEmpty  int
		codeOrLog int
	)
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if ch, n, ok := parseFenceLine(raw); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
				nonEmpty++
				codeOrLog++
				continue
			}
			if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(raw, " \t"), string(ch))) == "" {
				inFence = false
				nonEmpty++
				codeOrLog++
				continue
			}
		}
		if line == "" {
			continue
		}
		nonEmpty++
		if inFence || looksLikeCommandOrLogLine(line) {
			codeOrLog++
		}
	}
	return nonEmpty >= 3 && codeOrLog*10 >= nonEmpty*7
}

func isTableDominatedDoc(norm string) bool {
	lines := strings.Split(norm, "\n")
	nonEmpty := 0
	tableLines := 0
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		nonEmpty++
		if isMarkdownTableLine(line) {
			tableLines++
		}
	}
	return nonEmpty >= 3 && tableLines*10 > nonEmpty*6
}

func isMarkdownTableLine(trimmed string) bool {
	if strings.HasPrefix(trimmed, "|") && strings.Count(trimmed, "|") >= 2 {
		return true
	}
	return strings.Count(trimmed, "|") >= 2 && strings.Contains(trimmed, " | ")
}

func hasExistingDecisionBrief(trimmed string) bool {
	if strings.HasPrefix(trimmed, docBriefMarker) {
		return true
	}
	lines := strings.Split(trimmed, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		checked   int
	)
	for _, raw := range lines {
		if ch, n, ok := parseFenceLine(raw); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(raw, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if line == docBriefMarker || strings.HasPrefix(line, docBriefMarker) {
			return true
		}
		if level, title, isH := parseMarkdownHeading(line); isH && level <= 3 && isDecisionBriefBannerHeading(title) {
			return true
		}
		checked++
		if checked >= 20 {
			break
		}
	}
	return false
}

// validateBriefCandidate applies the lightweight deterministic post-guards.
// It returns stable guard codes; the hub's visiblewrite airlock remains the
// authoritative integrity check.
func validateBriefCandidate(rawBody, docTitle, ask, candidate string, precheck DocPrecheckReport) []string {
	if containsFencedCodeBlock(candidate) {
		return []string{"unexpected_code_fence"}
	}
	if strings.Contains(candidate, docBriefMarker) {
		return []string{"embedded_brief_marker"}
	}
	if strings.ContainsAny(candidate, "\u27e6\u27e7") {
		return []string{"unrendered_slot_placeholder"}
	}
	if hasDisallowedInvisibleOrControl(rawBody, candidate) {
		return []string{"invisible_control_chars"}
	}

	briefRunes := utf8.RuneCountInString(candidate)
	if briefRunes < docBriefMinRunes {
		return []string{"brief_too_short"}
	}
	if briefRunes > docBriefMaxRunes {
		return []string{"brief_too_long"}
	}

	banner, secs, structCode := parseAndValidateBriefSections(candidate)
	if structCode != "" {
		return []string{structCode}
	}

	allowedContext := rawBody
	if t := strings.TrimSpace(docTitle); t != "" {
		allowedContext += "\n" + t
	}
	if a := strings.TrimSpace(ask); a != "" {
		allowedContext += "\n" + a
	}
	if hasInventedLongNumericID(candidate, rawBody, allowedContext) {
		return []string{"invented_long_numeric_id"}
	}
	if hasInventedURL(candidate, allowedContext) {
		return []string{"invented_url"}
	}
	if hasRawNativeTag(candidate) {
		return []string{"raw_native_tag"}
	}
	openingSurface := banner + "\n" + secs[0].title + "\n" + secs[0].body
	if sectionEchoesFlaggedBareID(openingSurface, precheck.FlaggedBareIDs()) {
		return []string{"bare_id_echoed_in_section_1"}
	}
	return nil
}

type briefSection struct {
	title string
	body  string
}

func parseAndValidateBriefSections(candidate string) (banner string, sections []briefSection, errCode string) {
	lines := strings.Split(candidate, "\n")
	secLevel := 0
	curIdx := -1
	for _, raw := range lines {
		level, title, isH := parseMarkdownHeading(raw)
		if len(sections) == 0 {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			if isH {
				if banner == "" && level <= 2 && isDecisionBriefBannerHeading(title) {
					banner = title
					continue
				}
				if level >= 2 && level <= 4 {
					secLevel = level
					sections = append(sections, briefSection{title: title})
					curIdx = 0
					continue
				}
			}
			return "", nil, "unexpected_brief_preamble"
		}
		if isH {
			if level <= secLevel {
				sections = append(sections, briefSection{title: title})
				curIdx = len(sections) - 1
				continue
			}
		}
		if curIdx >= 0 {
			if sections[curIdx].body == "" {
				sections[curIdx].body = raw
			} else {
				sections[curIdx].body += "\n" + raw
			}
		}
	}
	if len(sections) < 4 {
		return "", nil, "missing_brief_sections"
	}
	if len(sections) > 4 {
		return "", nil, "extra_brief_sections"
	}
	for i := 0; i < 4; i++ {
		sections[i].body = strings.TrimSpace(sections[i].body)
		if sections[i].body == "" || countBriefProseRunes(sections[i].body) < 10 {
			return "", nil, "empty_brief_section_" + strconv.Itoa(i+1)
		}
	}
	if !matchesBriefSection1Heading(sections[0].title) ||
		!matchesBriefSection2Heading(sections[1].title) ||
		!matchesBriefSection3Heading(sections[2].title) ||
		!matchesBriefSection4Heading(sections[3].title) {
		return "", nil, "invalid_brief_section_headings"
	}
	if !section3HasDecisionStructure(sections[2].body) {
		return "", nil, "missing_decision_structure"
	}
	return banner, sections, ""
}

func countBriefProseRunes(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return n
}

func isDecisionBriefBannerHeading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"decision brief",
		"决策摘要", "决策简报",
		"決策摘要", "決策簡報",
		"意思決定ブリーフ", "決定ブリーフ", "意思決定サマリー", "決裁サマリー",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection1Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"problem", "background", "context", "overview",
		"问题", "問題", "背景", "目标", "目標", "摘要",
		"課題", "概要",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection2Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"status", "done", "progress", "completed",
		"现状", "現狀", "已完成", "进展", "進展", "当前状态", "當前狀態",
		"現状", "完了", "進捗", "ステータス",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection3Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"decision", "sign-off", "signoff", "pending", "approval",
		"拍板", "决策", "決策", "待确认", "待確認",
		"意思決定", "判断", "承認", "決定事項", "決裁",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection4Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"skip", "optional", "details",
		"可跳过", "可跳過", "跳过", "跳過", "选读", "選讀", "略读", "略讀",
		"スキップ", "省略", "読み飛ば",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// section3HasDecisionStructure requires at least three distinct decision
// elements across options, recommendation, rationale and cost of wrong choice.
func section3HasDecisionStructure(body string) bool {
	low := asciiLower(body)
	cues := 0
	if containsAnyCue(body, low,
		[]string{"选项", "選項", "备选", "備選", "二选一", "二選一", "方案A", "方案B", "方案 A", "方案 B", "選択肢", "案A", "案B", "案 A", "案 B"},
		[]string{"option", "options", "choice", "choices", "alternative", "alternatives"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"建议", "建議", "推荐", "推薦", "倾向", "傾向", "推奨", "提案"},
		[]string{"recommend", "recommendation", "recommended"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"理由", "依据", "依據", "权衡", "權衡", "原因", "因为", "因為", "未说明", "未說明", "未提供", "待补充", "待補充", "根拠", "トレードオフ", "記載なし", "未記載"},
		[]string{"rationale", "reason", "reasons", "trade-off", "tradeoff", "because", "not provided", "not specified", "missing rationale"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"代价", "代價", "风险", "風險", "误选", "誤選", "错选", "錯選", "后果", "後果", "否则", "否則", "リスク", "コスト", "影響", "誤った場合"},
		[]string{"cost", "wrong choice", "risk", "risks", "consequence", "otherwise"},
	) {
		cues++
	}
	return cues >= 3
}

func containsAnyCue(raw, low string, cjk, ascii []string) bool {
	for _, k := range cjk {
		if strings.Contains(raw, k) {
			return true
		}
	}
	for _, k := range ascii {
		if strings.Contains(k, " ") || strings.Contains(k, "-") {
			if hasASCIIPhraseWordBounded(low, k) {
				return true
			}
		} else if hasASCIIWord(low, k) {
			return true
		}
	}
	return false
}

func extractAllLongDigitRuns(s string) []string {
	var out []string
	seen := make(map[string]struct{})
	n := len(s)
	for i := 0; i < n; {
		if s[i] < '0' || s[i] > '9' {
			i++
			continue
		}
		j := i
		for j < n && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j-i >= 7 {
			tok := s[i:j]
			if _, dup := seen[tok]; !dup {
				seen[tok] = struct{}{}
				out = append(out, tok)
			}
		}
		i = j
	}
	return out
}

func hasInventedLongNumericID(candidate, rawBody, allowedContext string) bool {
	candIDs := extractAllLongDigitRuns(candidate)
	if len(candIDs) == 0 {
		return false
	}
	allowed := make(map[string]struct{})
	for _, id := range extractAllLongDigitRuns(rawBody) {
		allowed[id] = struct{}{}
	}
	for _, id := range extractAllLongDigitRuns(allowedContext) {
		allowed[id] = struct{}{}
	}
	for _, id := range candIDs {
		if _, ok := allowed[id]; !ok {
			return true
		}
	}
	return false
}

// hasInventedURL rejects http(s) URLs (raw or HTML-entity-encoded), dangerous
// URI schemes (javascript:, vbscript:, data:, file:, about:), and
// protocol-relative links in the brief that are not grounded in the source
// document or the title/ask context. The Core visiblewrite airlock runs the
// authoritative version; this is the extension's lightweight first guard.
func hasInventedURL(candidate, allowedContext string) bool {
	allowed := make(map[string]struct{})
	addAllowed := func(text string) {
		for _, u := range extractHTTPURLs(text) {
			if norm := normalizeGroundedURL(u); norm != "" {
				allowed[norm] = struct{}{}
			}
		}
		for _, dest := range extractSourceLinkDestinations(text) {
			if norm, ok := extractGroundedHTTPDest(dest); ok {
				allowed[norm] = struct{}{}
			}
		}
	}
	addAllowed(allowedContext)
	if decodedCtx := html.UnescapeString(allowedContext); decodedCtx != allowedContext {
		addAllowed(decodedCtx)
	}

	decodedCand := html.UnescapeString(candidate)

	checkLinkDests := func(text string) bool {
		for _, dest := range extractCandidateLinkDestinations(text) {
			if isDisallowedLinkDestination(dest, allowed) {
				return true
			}
		}
		return false
	}

	// Inspect structured link destinations on raw candidate first so entity-
	// encoded whitespace/control smuggling inside destinations is caught before
	// decoding, then also inspect decoded link destinations when entities exist.
	if checkLinkDests(candidate) {
		return true
	}
	if decodedCand != candidate && checkLinkDests(decodedCand) {
		return true
	}

	// Evaluate HTTP(S) URLs on the HTML-entity-decoded candidate before checking
	// raw tokens so grounded URLs encoded with entities (e.g. &amp;) match the
	// allowlist while ungrounded entity-encoded URLs still fail closed.
	for _, u := range extractHTTPURLs(decodedCand) {
		norm := normalizeGroundedURL(u)
		if norm == "" {
			continue
		}
		if _, ok := allowed[norm]; !ok {
			return true
		}
	}

	// Also inspect raw HTTP(S) URL tokens when entities are present so
	// entity-encoded control or whitespace characters cannot split a raw token
	// into an allowed prefix plus trailing smuggled payload.
	if decodedCand != candidate {
		for _, rawU := range extractHTTPURLsRaw(candidate) {
			if normRaw := normalizeGroundedURL(rawU); normRaw != "" {
				if _, ok := allowed[normRaw]; ok {
					continue
				}
			}
			unesc := html.UnescapeString(rawU)
			if unesc == rawU {
				return true
			}
			if stripAllWhitespaceAndInvisible(unesc) != unesc {
				return true
			}
			trimmed := strings.TrimRight(trimTrailingURLPunctuation(unesc), ">\"'")
			normUnesc := normalizeGroundedURL(trimmed)
			if normUnesc == "" {
				return true
			}
			if _, ok := allowed[normUnesc]; !ok {
				return true
			}
		}
	}

	return hasStandaloneDangerousScheme(decodedCand)
}

func extractGroundedHTTPDest(rawDest string) (string, bool) {
	dest := strings.TrimSpace(rawDest)
	if len(dest) >= 2 && dest[0] == '<' && dest[len(dest)-1] == '>' {
		dest = strings.TrimSpace(dest[1 : len(dest)-1])
	}
	unescaped := strings.TrimSpace(html.UnescapeString(dest))
	if unescaped == "" {
		return "", false
	}
	compact := stripAllWhitespaceAndInvisible(unescaped)
	lowCompact := asciiLower(compact)
	if !strings.HasPrefix(lowCompact, "http://") && !strings.HasPrefix(lowCompact, "https://") {
		return "", false
	}
	if compact != unescaped {
		return "", false
	}
	norm := normalizeGroundedURL(unescaped)
	return norm, norm != ""
}

func isDisallowedLinkDestination(rawDest string, allowed map[string]struct{}) bool {
	dest := strings.TrimSpace(rawDest)
	if len(dest) >= 2 && dest[0] == '<' && dest[len(dest)-1] == '>' {
		dest = strings.TrimSpace(dest[1 : len(dest)-1])
	} else if strings.HasPrefix(dest, "<") {
		dest = strings.TrimSpace(strings.TrimLeft(dest, "<"))
	}
	unescaped := strings.TrimSpace(html.UnescapeString(dest))
	if unescaped == "" {
		return false
	}
	compact := stripAllWhitespaceAndInvisible(unescaped)
	lowCompact := asciiLower(compact)
	if hasDangerousSchemePrefix(lowCompact) || strings.HasPrefix(lowCompact, "//") {
		return true
	}
	if strings.HasPrefix(lowCompact, "http://") || strings.HasPrefix(lowCompact, "https://") {
		if compact != unescaped {
			return true
		}
		norm := normalizeGroundedURL(unescaped)
		if norm == "" {
			return true
		}
		_, ok := allowed[norm]
		return !ok
	}
	return false
}

func hasDangerousSchemePrefix(lowCompact string) bool {
	return strings.HasPrefix(lowCompact, "javascript:") ||
		strings.HasPrefix(lowCompact, "vbscript:") ||
		strings.HasPrefix(lowCompact, "data:") ||
		strings.HasPrefix(lowCompact, "file:") ||
		strings.HasPrefix(lowCompact, "about:")
}

func stripAllWhitespaceAndInvisible(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || unicode.IsControl(r) || isLineOrParagraphSeparator(r) {
			return -1
		}
		return r
	}, s)
}

func hasStandaloneDangerousScheme(decoded string) bool {
	norm := normalizeLF(decoded)
	for i := 0; i < len(norm); i++ {
		if norm[i] != ':' {
			continue
		}
		if matched, usedSpace := matchSchemeBeforeColon(norm, i, "javascript", true); matched {
			if !usedSpace || hasNonSpaceAfterColon(norm, i+1) {
				return true
			}
		}
		if matched, usedSpace := matchSchemeBeforeColon(norm, i, "vbscript", true); matched {
			if !usedSpace || hasNonSpaceAfterColon(norm, i+1) {
				return true
			}
		}
		if matched, _ := matchSchemeBeforeColon(norm, i, "file", false); matched {
			if hasFilePathStartAfterColon(norm, i+1) {
				return true
			}
		}
		if matched, _ := matchSchemeBeforeColon(norm, i, "data", false); matched {
			if hasDataPayloadAfterColon(norm, i+1) {
				return true
			}
		}
		if matched, _ := matchSchemeBeforeColon(norm, i, "about", false); matched {
			if hasAboutPayloadAfterColon(norm, i+1) {
				return true
			}
		}
	}
	return false
}

func isSchemeInternalIgnoredRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || isLineOrParagraphSeparator(r) || (unicode.IsSpace(r) && r != ' ')
}

// matchSchemeBeforeColon walks backwards from colonIdx matching target letters
// (case-insensitively) while stripping scheme-internal control, invisible, and
// whitespace characters, then verifies an ASCII word boundary before the scheme.
// Because scanning stops at any non-matching rune (including any prior ':'),
// total work across all colons in a string is strictly O(len(s)).
func matchSchemeBeforeColon(s string, colonIdx int, target string, allowASCIISpace bool) (matched bool, usedSpace bool) {
	pos := colonIdx
	for k := len(target) - 1; k >= 0; k-- {
		for pos > 0 {
			r, sz := utf8.DecodeLastRuneInString(s[:pos])
			if isSchemeInternalIgnoredRune(r) {
				pos -= sz
				continue
			}
			if allowASCIISpace && r == ' ' {
				usedSpace = true
				pos -= sz
				continue
			}
			break
		}
		if pos <= 0 {
			return false, false
		}
		r, sz := utf8.DecodeLastRuneInString(s[:pos])
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		if r != rune(target[k]) {
			return false, false
		}
		pos -= sz
	}
	if pos > 0 && isASCIIIdentChar(s[pos-1]) {
		return false, false
	}
	return true, usedSpace
}

// skipPayloadIgnored skips invisible format runes and non-newline control runes
// (such as tab or NUL) after a scheme colon while leaving spaces and newlines
// intact so ordinary prose labels like "about: the plan" or "data:\n, ..." stay
// undisturbed.
func skipPayloadIgnored(s string, from int) int {
	i := from
	for i < len(s) {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && r != '\n' && r != '\r') {
			i += sz
			continue
		}
		break
	}
	return i
}

func hasNonSpaceAfterColon(s string, from int) bool {
	i := skipPayloadIgnored(s, from)
	if i >= len(s) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return !unicode.IsSpace(r) && !isLineOrParagraphSeparator(r)
}

func hasFilePathStartAfterColon(s string, from int) bool {
	i := skipPayloadIgnored(s, from)
	return i < len(s) && (s[i] == '/' || s[i] == '\\')
}

// hasDataPayloadAfterColon detects RFC 2397 data: URIs
// (data:[mediatype][;base64],...) without flagging ordinary prose labels like
// "data: 100 rows".
func hasDataPayloadAfterColon(s string, from int) bool {
	var buf [128]byte
	n := 0
	for i := from; i < len(s) && n < len(buf); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		if unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && r != '\n' && r != '\r') {
			continue
		}
		if unicode.IsSpace(r) || isLineOrParagraphSeparator(r) || r >= utf8.RuneSelf {
			break
		}
		b := byte(r)
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		buf[n] = b
		n++
	}
	if n == 0 {
		return false
	}
	if buf[0] == ',' || buf[0] == ';' {
		return true
	}
	i := 0
	for i < n && isMIMETokenChar(buf[i]) {
		i++
	}
	if i > 0 && i < n && buf[i] == '/' {
		j := i + 1
		for j < n && isMIMETokenChar(buf[j]) {
			j++
		}
		if j > i+1 && j < n && (buf[j] == ',' || buf[j] == ';') {
			return true
		}
	}
	return false
}

// hasAboutPayloadAfterColon detects standalone about: URI payloads (such as
// about:blank or about:srcdoc) while keeping ordinary prose labels like
// "about: the plan" or "about:\nblank screens" allowed.
func hasAboutPayloadAfterColon(s string, from int) bool {
	i := skipPayloadIgnored(s, from)
	if i >= len(s) {
		return false
	}
	c := s[i]
	return isASCIIAlnum(c) || c == '%' || c == '/' || c == '_' || c == '-'
}

func isMIMETokenChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
		c == '!' || c == '#' || c == '$' || c == '&' || c == '^' || c == '_' || c == '.' || c == '+' || c == '-'
}

func extractSourceLinkDestinations(text string) []string {
	return extractLinkDestinations(text, false)
}

func extractCandidateLinkDestinations(text string) []string {
	return extractLinkDestinations(text, true)
}

func extractLinkDestinations(text string, includeUnclosedInline bool) []string {
	norm := normalizeLF(text)
	var out []string
	out = append(out, extractMarkdownInlineLinkDests(norm, includeUnclosedInline)...)
	out = append(out, extractMarkdownRefLinkDests(norm)...)
	out = append(out, extractHTMLAttrLinkDests(norm)...)
	out = append(out, extractAngleAutolinkDests(norm)...)
	return out
}

func extractMarkdownInlineLinkDests(norm string, includeUnclosed bool) []string {
	if !strings.Contains(norm, "](") {
		return nil
	}
	var matchParen []int
	if strings.Count(norm, "](") >= 2 {
		matchParen = buildBalancedParenTable(norm)
	}
	var out []string
	n := len(norm)
	scanPos := 0
	lastOpenBracket := -1
	lastBlank := -1
	for offset := 0; offset < n; {
		rel := strings.Index(norm[offset:], "](")
		if rel < 0 {
			break
		}
		closeBracket := offset + rel
		openParen := closeBracket + 1
		offset = openParen + 1
		for scanPos < closeBracket {
			if norm[scanPos] == '[' {
				lastOpenBracket = scanPos
			} else if norm[scanPos] == '\n' && scanPos > 0 && norm[scanPos-1] == '\n' {
				lastBlank = scanPos
			}
			scanPos++
		}
		if lastOpenBracket <= lastBlank {
			continue
		}
		var closeParen int
		if matchParen != nil {
			closeParen = matchParen[openParen]
		} else {
			closeParen = findBalancedParen(norm, openParen+1)
		}
		if closeParen > openParen {
			if dest := parseMarkdownLinkDest(norm[openParen+1 : closeParen]); dest != "" {
				if includeUnclosed && dest[0] == '<' && dest[len(dest)-1] != '>' {
					dest = strings.TrimSpace(strings.TrimLeft(dest, "<"))
				}
				if dest != "" {
					out = append(out, dest)
				}
			}
			continue
		}
		if !includeUnclosed {
			continue
		}
		// Candidate-only fallback for inline links whose parentheses are not
		// balanced (e.g. [Go](https://host/Go_(lang) or [x](<//host/a (b>)).
		// Both branches keep scan intervals pairwise disjoint so the full pass
		// stays strictly O(N).
		start := openParen + 1
		for start < n && (norm[start] == ' ' || norm[start] == '\t') {
			start++
		}
		end := start
		closedAngle := false
		if start < n && norm[start] == '<' {
			// Angle-bracketed destinations may contain spaces, '(' / ')', and
			// "](". Advance past any consecutive leading '<' and scan to the
			// closing '>' while stopping on newlines or any unescaped '<'.
			// Because the first '<' of every run entering this branch is
			// preceded by '(', ' ', or '\t' (never '\\'), any earlier scan
			// stops at that unescaped '<', keeping scan intervals pairwise
			// disjoint and total work strictly O(N).
			for start+1 < n && norm[start+1] == '<' {
				start++
			}
			end = start + 1
			escaped := false
			for end < n {
				c := norm[end]
				if c == '\n' || c == '\r' {
					break
				}
				if escaped {
					escaped = false
					end++
					continue
				}
				if c == '\\' {
					escaped = true
					end++
					continue
				}
				if c == '<' {
					break
				}
				if c == '>' {
					end++
					closedAngle = true
					break
				}
				end++
			}
			if closedAngle {
				if dest := parseMarkdownLinkDest(norm[start:end]); dest != "" {
					out = append(out, dest)
				}
				continue
			}
			// Unclosed '<...' (stopped at nested '<', newline, or EOF): strip
			// the orphan leading '<' so it cannot mask "//", an ungrounded
			// http(s) URL, or a dangerous scheme.
			dest := strings.TrimSpace(norm[start+1 : end])
			if strings.HasSuffix(dest, ")") {
				dest = strings.TrimSuffix(dest, ")")
			}
			if dest != "" {
				out = append(out, dest)
			}
			continue
		}
		for end < n {
			c := norm[end]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				break
			}
			if c == ']' && end+1 < n && norm[end+1] == '(' {
				break
			}
			end++
		}
		if dest := parseMarkdownLinkDest(norm[start:end]); dest != "" {
			if strings.HasSuffix(dest, ")") {
				dest = strings.TrimSuffix(dest, ")")
			}
			if dest != "" {
				out = append(out, dest)
			}
		}
	}
	return out
}

func findBalancedParen(s string, from int) int {
	depth := 1
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func parseMarkdownLinkDest(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if s[0] == '<' {
		if gt := strings.IndexByte(s[1:], '>'); gt >= 0 {
			return s[:gt+2]
		}
		return s
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' || s[i] == '\n' {
			return s[:i]
		}
	}
	return s
}

func extractMarkdownRefLinkDests(norm string) []string {
	lines := strings.Split(norm, "\n")
	var out []string
	for idx, rawLine := range lines {
		line := stripMarkdownContainerPrefix(rawLine)
		i := 0
		for i < len(line) && i < 3 && line[i] == ' ' {
			i++
		}
		if i >= len(line) || line[i] != '[' {
			continue
		}
		closeBracket := findSameLineCloseBracket(line, i+1)
		if closeBracket <= i+1 || closeBracket+1 >= len(line) || line[closeBracket+1] != ':' {
			continue
		}
		if dest := parseMarkdownLinkDest(line[closeBracket+2:]); dest != "" {
			out = append(out, dest)
			continue
		}
		if idx+1 < len(lines) {
			nextLine := stripBlockquotePrefix(lines[idx+1])
			if dest := parseMarkdownLinkDest(nextLine); dest != "" {
				out = append(out, dest)
			}
		}
	}
	return out
}

// stripMarkdownContainerPrefix removes leading CommonMark blockquote (`>`) and
// unordered/ordered list item (`- `, `* `, `+ `, `1. `, `1) `) markers
// (including nested combinations) so reference link definitions inside
// containers are still inspected.
func stripMarkdownContainerPrefix(line string) string {
	s := line
	for {
		i := 0
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			return s
		}
		if s[i] == '>' {
			j := i + 1
			if j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			s = s[j:]
			continue
		}
		if (s[i] == '-' || s[i] == '*' || s[i] == '+') && i+1 < len(s) && (s[i+1] == ' ' || s[i+1] == '\t') {
			j := i + 2
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			s = s[j:]
			continue
		}
		if s[i] >= '0' && s[i] <= '9' {
			d := i
			for d < len(s) && d-i < 9 && s[d] >= '0' && s[d] <= '9' {
				d++
			}
			if d > i && d+1 < len(s) && (s[d] == '.' || s[d] == ')') && (s[d+1] == ' ' || s[d+1] == '\t') {
				j := d + 2
				for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
				s = s[j:]
				continue
			}
		}
		return s
	}
}

// stripBlockquotePrefix removes leading CommonMark blockquote (`>`) markers
// from a continuation line without stripping a new list item marker.
func stripBlockquotePrefix(line string) string {
	s := line
	for {
		i := 0
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i < len(s) && s[i] == '>' {
			j := i + 1
			if j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			s = s[j:]
			continue
		}
		return s
	}
}

func extractHTMLAttrLinkDests(norm string) []string {
	low := asciiLower(norm)
	if !strings.Contains(low, "href") && !strings.Contains(low, "src") {
		return nil
	}
	var out []string
	n := len(norm)
	for i := 0; i < n; {
		attrLen := 0
		if n-i >= 4 && low[i:i+4] == "href" {
			attrLen = 4
		} else if n-i >= 3 && low[i:i+3] == "src" {
			attrLen = 3
		}
		if attrLen == 0 || (i > 0 && isASCIIIdentChar(low[i-1])) {
			i++
			continue
		}
		j := i + attrLen
		for j < n && (norm[j] == ' ' || norm[j] == '\t' || norm[j] == '\n') {
			j++
		}
		if j >= n || norm[j] != '=' {
			i += attrLen
			continue
		}
		j++
		for j < n && (norm[j] == ' ' || norm[j] == '\t' || norm[j] == '\n') {
			j++
		}
		if j >= n {
			break
		}
		if norm[j] == '"' || norm[j] == '\'' {
			quote := norm[j]
			valStart := j + 1
			valEnd := strings.IndexByte(norm[valStart:], quote)
			if valEnd < 0 {
				i = valStart
				continue
			}
			if val := strings.TrimSpace(norm[valStart : valStart+valEnd]); val != "" {
				out = append(out, val)
			}
			i = valStart + valEnd + 1
			continue
		}
		valStart := j
		for j < n && norm[j] != ' ' && norm[j] != '\t' && norm[j] != '\n' && norm[j] != '>' && norm[j] != '"' && norm[j] != '\'' && norm[j] != '`' {
			j++
		}
		if val := strings.TrimSpace(norm[valStart:j]); val != "" {
			out = append(out, val)
		}
		i = j
	}
	return out
}

func extractAngleAutolinkDests(norm string) []string {
	if !strings.ContainsRune(norm, '<') {
		return nil
	}
	var out []string
	n := len(norm)
	for i := 0; i < n; {
		if norm[i] != '<' {
			i++
			continue
		}
		j := i + 1
		for j < n && norm[j] != '>' && norm[j] != '<' && norm[j] != '\n' && norm[j] != ' ' && norm[j] != '\t' {
			j++
		}
		if j < n && norm[j] == '>' && j > i+1 {
			inner := norm[i+1 : j]
			if strings.ContainsAny(inner, ":&") || strings.HasPrefix(inner, "//") {
				out = append(out, inner)
			}
			i = j + 1
			continue
		}
		i++
	}
	return out
}

// trimTrailingURLPunctuation removes trailing sentence punctuation while
// keeping a closing parenthesis that is paired with an earlier opening one.
func trimTrailingURLPunctuation(u string) string {
	lastKeep := -1
	depth := 0
	for i := 0; i < len(u); i++ {
		switch u[i] {
		case '(':
			depth++
			lastKeep = i
		case ')':
			if depth > 0 {
				depth--
				lastKeep = i
			}
		case '.', ',', ';', ':', '!', '?':
		default:
			lastKeep = i
		}
	}
	if lastKeep < 0 {
		return ""
	}
	return u[:lastKeep+1]
}

func normalizeGroundedURL(u string) string {
	trimmed := trimTrailingURLPunctuation(u)
	parsed, err := url.Parse(trimmed)
	if err == nil && parsed.Scheme != "" && parsed.Host != "" {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		return strings.TrimRight(parsed.String(), "/")
	}
	return strings.TrimRight(trimmed, "/")
}

func isHTTPURLStopRune(r rune) bool {
	if unicode.IsSpace(r) || unicode.IsControl(r) || isLineOrParagraphSeparator(r) {
		return true
	}
	switch r {
	case '<', '>', '"', '\'', '{', '}', '`',
		'。', '，', '、', '；', '：', '！', '？', '（', '）', '【', '】', '《', '》', '「', '」':
		return true
	}
	return false
}

func extractHTTPURLsRaw(s string) []string {
	var out []string
	n := len(s)
	for i := 0; i < n; {
		if (i == 0 || !isASCIIAlphaByte(s[i-1])) &&
			((n-i >= 8 && strings.EqualFold(s[i:i+8], "https://")) ||
				(n-i >= 7 && strings.EqualFold(s[i:i+7], "http://"))) {
			start := i
			parenDepth := 0
			bracketDepth := 0
			for i < n {
				r, sz := utf8.DecodeRuneInString(s[i:])
				switch r {
				case '(':
					parenDepth++
					i += sz
					continue
				case ')':
					if parenDepth == 0 {
						goto done
					}
					parenDepth--
					i += sz
					continue
				case '[':
					bracketDepth++
					i += sz
					continue
				case ']':
					if bracketDepth == 0 {
						goto done
					}
					bracketDepth--
					i += sz
					continue
				}
				if isHTTPURLStopRune(r) {
					break
				}
				i += sz
			}
		done:
			out = append(out, s[start:i])
			continue
		}
		i++
	}
	return out
}

func extractHTTPURLs(s string) []string {
	raw := extractHTTPURLsRaw(s)
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, len(raw))
	for i, u := range raw {
		out[i] = trimTrailingURLPunctuation(u)
	}
	return out
}

// hasRawNativeTag rejects raw or HTML-entity-encoded native mention/markup tags
// such as <at ...>, <at/>, </at>, <atuser...>, or <mention...> that the model
// must not invent.
func hasRawNativeTag(candidate string) bool {
	if containsRawNativeTag(candidate) {
		return true
	}
	if decoded := html.UnescapeString(candidate); decoded != candidate {
		return containsRawNativeTag(decoded)
	}
	return false
}

func containsRawNativeTag(s string) bool {
	low := asciiLower(normalizeLF(s))
	if strings.Contains(low, "<atuser") || strings.Contains(low, "</atuser") ||
		strings.Contains(low, "<mention") || strings.Contains(low, "</mention") {
		return true
	}
	for _, prefix := range []string{"<at", "</at"} {
		for i := 0; i < len(low); {
			rel := strings.Index(low[i:], prefix)
			if rel < 0 {
				break
			}
			after := i + rel + len(prefix)
			if after >= len(low) {
				break
			}
			r, _ := utf8.DecodeRuneInString(low[after:])
			if r == '>' || r == '/' || r == '_' || unicode.IsSpace(r) || isLineOrParagraphSeparator(r) {
				return true
			}
			i = after
		}
	}
	return false
}

func sectionEchoesFlaggedBareID(sectionBody string, flaggedBareIDs []string) bool {
	if len(flaggedBareIDs) == 0 || strings.TrimSpace(sectionBody) == "" {
		return false
	}
	flagged := make(map[string]struct{}, len(flaggedBareIDs))
	for _, id := range flaggedBareIDs {
		if id != "" {
			flagged[id] = struct{}{}
		}
	}
	for _, id := range extractAllLongDigitRuns(sectionBody) {
		if _, bad := flagged[id]; bad {
			return true
		}
	}
	return false
}

func extractDocFirstHeadingTitle(rawBody string) string {
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
	)
	for _, line := range strings.Split(normalizeLF(rawBody), "\n") {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, isH := parseMarkdownHeading(line); isH && level == 1 && title != "" {
			return title
		}
	}
	return ""
}

// sortedUniqueCodes returns the stable sorted union of codes.
func sortedUniqueCodes(groups ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, group := range groups {
		for _, c := range group {
			if c == "" {
				continue
			}
			if _, dup := seen[c]; dup {
				continue
			}
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}
