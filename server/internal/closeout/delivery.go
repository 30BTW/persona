package closeout

import (
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// DeliveryBlock accepts the reply's own final record, not a quoted example or an earlier reference.
// The general closeout parser intentionally also serves transcripts and does not impose these ownership rules.
func DeliveryBlock(text string) string {
	if report, ok := textfmt.FinalWorkReport(text); ok {
		return text[report.Start:report.End]
	}
	if !strings.Contains(text, "<closeout") {
		return ""
	}
	text = strings.TrimRight(text, " \t\r\n") // keep first-line indentation: an indented example is not the reply
	if footer := strings.LastIndex(text, "\n<oai-mem-citation>"); footer >= 0 && strings.HasSuffix(text, "</oai-mem-citation>") {
		text = strings.TrimRight(text[:footer], " \t\r\n") // runtime citation metadata may follow the agent's final record
	}
	var lines []string
	fence := ""
	inCloseout := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
			continue
		}
		if strings.HasPrefix(trimmed, ">") || !inCloseout && (strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t")) {
			continue
		}
		if strings.HasPrefix(trimmed, "<closeout") {
			inCloseout = true
		}
		lines = append(lines, trimmed)
		if strings.HasSuffix(trimmed, "</closeout>") {
			inCloseout = false
		}
	}
	reply := strings.TrimSpace(strings.Join(lines, "\n"))
	start := strings.LastIndex(reply, "\n<closeout")
	if start >= 0 {
		start++
	} else if strings.HasPrefix(reply, "<closeout") {
		start = 0
	}
	if start < 0 || !strings.HasSuffix(reply, "</closeout>") {
		return ""
	}
	block := reply[start:]
	if _, _, ok := Parse(block); !ok {
		return ""
	}
	return block
}
