package main

import (
	"encoding/json"
	"regexp"
	"strings"
)

type parsedOncallMeta struct {
	runEvidence
	Signal          string   `json:"signal"`
	Finding         string   `json:"finding"`
	RunID           string   `json:"run_id"`
	FollowupOf      string   `json:"followup_of"`
	Title           string   `json:"title"`
	Severity        string   `json:"severity"`
	NeedsCodeChange *bool    `json:"needs_code_change"`
	Service         string   `json:"service"`
	Region          string   `json:"region"`
	BusinessIDs     []string `json:"business_ids"`
	LogIDs          []string `json:"log_ids"`
	NewPitfall      string   `json:"new_pitfall"`
	HandoffService  string   `json:"handoff_service"`
	HandoffTargets  []string `json:"handoff_targets"`
	HandoffReason   string   `json:"handoff_reason"`
}

var (
	logIDExtractRe    = regexp.MustCompile(`\b((?i:[0-9a-f]{16,64}|(?:log|trace|req)[_-][a-z0-9_-]{4,64}))\b`)
	waitingLineRe     = regexp.MustCompile(`(?i)^\s*(?:waiting\s+for\b.*|正在等待.*(?:任务|工具|命令|结果|返回|完成).*|let\s+me\s+(?:wait|check)\s+(?:for\s+)?(?:the\s+)?background\s+task.*)$`)
	oncallMetaOpenRe  = regexp.MustCompile(`(?i)<ONCALL_META>`)
	oncallMetaCloseRe = regexp.MustCompile(`(?i)</ONCALL_META>`)
)

// findLastOncallMetaSpan locates the last innermost <ONCALL_META>...</ONCALL_META> block
// (searching from the end backwards so an earlier literal "<ONCALL_META>" mention in prose
// never swallows body content or breaks JSON parsing of the trailing metadata block).
func findLastOncallMetaSpan(raw string) (blockStart, blockEnd int, inner string, ok bool) {
	closes := oncallMetaCloseRe.FindAllStringIndex(raw, -1)
	if len(closes) == 0 {
		return 0, 0, "", false
	}
	for i := len(closes) - 1; i >= 0; i-- {
		closeStart, closeEnd := closes[i][0], closes[i][1]
		searchStart := 0
		if i > 0 {
			searchStart = closes[i-1][1]
		}
		opens := oncallMetaOpenRe.FindAllStringIndex(raw[searchStart:closeStart], -1)
		if len(opens) == 0 {
			continue
		}
		lastOpen := opens[len(opens)-1]
		openStart := searchStart + lastOpen[0]
		openEnd := searchStart + lastOpen[1]
		return openStart, closeEnd, strings.TrimSpace(raw[openEnd:closeStart]), true
	}
	return 0, 0, "", false
}

// stripOncallMetaBlocks removes complete innermost <ONCALL_META>...</ONCALL_META> blocks
// without deleting prose between a stray literal <ONCALL_META> and a later real block.
func stripOncallMetaBlocks(raw string) string {
	cur := raw
	for i := 0; i < 16; i++ {
		start, end, _, ok := findLastOncallMetaSpan(cur)
		if !ok {
			break
		}
		cur = cur[:start] + cur[end:]
	}
	return cur
}

func extractLogIDs(text string) (logIDs []string) {
	logSeen := map[string]bool{}
	for _, m := range logIDExtractRe.FindAllStringSubmatch(text, -1) {
		if len(m) > 1 && m[1] != "" && !logSeen[m[1]] {
			logSeen[m[1]] = true
			logIDs = append(logIDs, m[1])
			if len(logIDs) >= 10 {
				break
			}
		}
	}
	return logIDs
}

func sanitizeAssistantReply(raw string) string {
	lines := strings.Split(raw, "\n")
	startIdx := 0
	for startIdx < len(lines) {
		line := strings.TrimSpace(lines[startIdx])
		if line == "" || waitingLineRe.MatchString(line) {
			startIdx++
			continue
		}
		break
	}
	cleaned := strings.TrimSpace(strings.Join(lines[startIdx:], "\n"))
	if cleaned != "" {
		return cleaned
	}
	return strings.TrimSpace(raw)
}

func parseAndStripOncallMeta(raw string) (string, parsedOncallMeta) {
	start, end, inner, ok := findLastOncallMetaSpan(raw)
	if !ok {
		return sanitizeAssistantReply(raw), parsedOncallMeta{}
	}
	stripped := raw[:start] + raw[end:]
	cleanReply := sanitizeAssistantReply(stripped)
	var meta parsedOncallMeta
	if err := json.Unmarshal([]byte(inner), &meta); err != nil {
		return cleanReply, parsedOncallMeta{}
	}
	meta.Problem = nonEmpty(meta.Problem, meta.Signal)
	meta.RootCause = nonEmpty(meta.RootCause, meta.Finding)
	// A suggested public note is optional and has a different audience.
	// Never persist a private path or credential there, even on explicit replies.
	if detectUnsafeLocalAbsPath(meta.NewPitfall) != "" || hasUnsafeSecret(meta.NewPitfall) {
		meta.NewPitfall = ""
	}
	if meta.Kind == "correction" {
		meta.FollowupType = "correction"
	}
	return cleanReply, meta
}
