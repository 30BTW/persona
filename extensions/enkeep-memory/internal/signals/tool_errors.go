package signals

import (
	"regexp"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

var errorVariables = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)(?:[a-z]:[\\/](?:[^\\/\s]+[\\/])*temp[\\/]|/(?:private/)?(?:var/(?:tmp|folders)|tmp)/)[^\s'"\x60,;)]+`), "<temp>"},
	{regexp.MustCompile(`(?i)\b(task|todo|session|run|call)[_ -]?id\s*[:=]\s*["']?[a-z0-9][a-z0-9._-]*["']?`), "${1}_id=<id>"},
	{regexp.MustCompile(`(?i)\b(?:task|todo|session|run|call)(?:[_ -]?id)?[:= _-]+(?:[0-9a-f-]{4,}|[a-z][a-z0-9]*-[0-9][a-z0-9-]*)\b`), "<id>"},
	{regexp.MustCompile(`(?i)\b[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\b|\b[0-9a-f]{7,40}\b`), "<rev>"},
	{regexp.MustCompile(`(?i)\bline\s+[0-9]+(?::[0-9]+)?\b`), "<line>"},
	{regexp.MustCompile(`(?i)(\b[\w.-]+\.[a-z][a-z0-9]*):[0-9]+(?::[0-9]+)?\b`), "${1}:<line>"},
}

func normalizeToolErrorDiagnostic(diagnostic string) string {
	template := strings.TrimSpace(verify.Redact(diagnostic))
	if template == "" {
		return ""
	}
	for _, rule := range errorVariables {
		template = rule.pattern.ReplaceAllString(template, rule.replacement)
	}
	return strings.Join(strings.Fields(template), " ")
}

func toolErrorKey(tool, diagnostic string) string {
	template := normalizeToolErrorDiagnostic(diagnostic)
	if template == "" {
		return ""
	}
	return hash("tool diagnostic", strings.TrimSpace(tool), template)[:10]
}

func groupErrors(cs []call) []call {
	grouped := make([]call, 0, len(cs))
	first := map[string]int{}
	for _, c := range cs {
		if c.errorKey != "" {
			if i, ok := first[c.errorKey]; ok {
				grouped[i].Count++
				continue
			}
			first[c.errorKey] = len(grouped)
			c.Count = 1
		}
		grouped = append(grouped, c)
	}
	size := 0
	for i, c := range grouped {
		size += len(c.Input) + len(c.Result) + 40
		if size > segmentBudget {
			return grouped[:i]
		}
	}
	return grouped
}

func incompleteInput(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "" || strings.Contains(s, "…") || strings.Contains(s, "...") ||
		strings.Contains(s, "[secret]") || strings.Contains(s, "truncated") ||
		strings.Contains(s, "folded") || strings.Contains(s, "omitted") || strings.Contains(s, "collapsed") || strings.Contains(s, "[redacted]")
}

// Index only calls that survived grouping and the prompt budget. A retry needs two
// consecutive completed attempts for the same tool in execution order. A hidden or
// grouped failure cannot prove that the input shown for a later success was unchanged.
func shownCallEvidence(all, shown []call) map[int]call {
	bySeq := make(map[int]call, 2*len(shown))
	put := func(c call) {
		bySeq[c.Seq] = c
		if c.ResultSeq != 0 {
			bySeq[c.ResultSeq] = c
		}
	}
	for _, c := range shown {
		c.unknownRetryInputs = c.Error && c.InputHidden
		put(c)
	}
	previous := map[string]call{}
	for _, c := range all {
		prev := previous[c.Tool]
		previous[c.Tool] = c
		if c.Tool == "" || !prev.Error || prev.ResultSeq >= c.Seq || c.Error || c.ResultSeq == 0 {
			continue
		}
		before, seenBefore := bySeq[prev.Seq]
		after, seenAfter := bySeq[c.Seq]
		opaque := !seenBefore || !seenAfter || before.Count > 1 || before.InputHidden || after.InputHidden
		same := !opaque && before.Input != "" && before.Input == after.Input
		if seenBefore {
			before.verifiedRetry = same
			before.unknownRetryInputs = opaque
			put(before)
		}
		if seenAfter {
			after.verifiedRetry = same
			after.unknownRetryInputs = opaque
			put(after)
		}
	}
	return bySeq
}
