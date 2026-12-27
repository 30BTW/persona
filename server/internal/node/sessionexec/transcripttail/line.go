package transcripttail

import (
	"bytes"
	"time"

	"github.com/nwverse/persona/server/internal/transcript"
)

// Line reads one line of a transcript's end into tm, as the quick read does: tail is the tree the line takes its place
// in (nil when the lines are not followed in one).
func Line(line []byte, tm *transcript.Meta, tail *transcript.Tail) {
	// Skip parsing big tool results; they still count as activity (a turn that ended on one would otherwise look
	// finished earlier, and a look at it in the app in between would count as having seen the end). Not a compaction
	// summary or a meta line: no prompt (Claude Code compacts on its own while idle, and its 17 KB summary read as one
	// left the session working for hours, #5967); the parser reads them as what they are. Nor a prompt of an Orca chat:
	// most are that long, and who wrote one is in what Orca put in front.
	if bytes.Contains(line, []byte(`"type":"user"`)) && len(line) > 8<<10 && !notAPrompt(line) && !transcript.OrcaPrompt(line) {
		tm.ObserveSkippedUserLine(line)
		ts := LineTime(line)
		if ts.After(tm.LastActivity) {
			tm.LastActivity = ts
		}
		if mode, modeTS, ok := transcript.TopLevelPermissionMode(line); ok {
			tm.PermissionMode = mode
			if !modeTS.IsZero() {
				tm.ModeAt = modeTS
			} else if !ts.IsZero() {
				tm.ModeAt = ts
			} else {
				tm.ModeAt = tm.Updated
			}
		}
		if !bytes.Contains(line, []byte(`"tool_result"`)) {
			tm.LastTool = nil // a long prompt: a new turn
			if !tm.Codex {
				tm.TurnOpen, tm.TurnClosed = true, false
				tm.ClaudeTurnStartedFromLine(bytes.Contains(line, []byte(`<task-notification>`)), line) // the last turn's error is over
			}
			if !bytes.Contains(line, []byte(`"isMeta":true`)) && ts.After(tm.LastPromptAt) {
				tm.LastPromptAt = ts
			}
		}
		if !tm.Codex && tail != nil {
			tail.Skipped(line) // its place in the tree: a rewound turn with it in is still found, and hidden whole
		}
		return
	}
	items := transcript.ParseLine(0, line, tm)
	if tail != nil {
		tail.Line(tm, items)
	}
}

var (
	utf8BOM      = []byte{0xef, 0xbb, 0xbf}
	timestampKey = []byte(`"timestamp"`)
)

// LineTime reads a transcript line's own "timestamp" without decoding it (Claude Code writes it after the message, so
// the last one; quotes inside the message are escaped and do not match).
func LineTime(line []byte) time.Time {
	search := line
	for {
		i := bytes.LastIndex(search, timestampKey)
		if i < 0 {
			return time.Time{}
		}
		if !escapedQuote(line, i) {
			rest := skipJSONSpace(line[i+len(timestampKey):])
			if len(rest) > 0 && rest[0] == ':' {
				rest = skipJSONSpace(rest[1:])
				if len(rest) > 0 && rest[0] == '"' {
					rest = rest[1:]
					if j := bytes.IndexByte(rest, '"'); j > 0 {
						if t, err := time.Parse(time.RFC3339Nano, string(rest[:j])); err == nil {
							return t
						}
					}
				}
			}
		}
		search = search[:i]
	}
}

func skipJSONSpace(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\t' || b[0] == '\r' || b[0] == '\n') {
		b = b[1:]
	}
	return b
}

func escapedQuote(line []byte, quoteIdx int) bool {
	slashes := 0
	for k := quoteIdx - 1; k >= 0 && line[k] == '\\'; k-- {
		slashes++
	}
	return slashes%2 == 1
}
