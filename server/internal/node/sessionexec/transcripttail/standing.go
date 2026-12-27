package transcripttail

import (
	"bytes"
	"io"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// standingReach is how far back StandingWords looks: about a hundred quiet turns of half a megabyte each.
	standingReach = 64 << 20
	standingBlock = 512 << 10
	// standingLineMost: a longer line is a tool's result or a picture, never the words looked for.
	standingLineMost = 4 << 20
)

// StandingWords is what an agent said last, and when, outside its turns that ended with nothing to say (a bot's NO_REPLY
// in Orca: transcript.Meta.QuietEnd): what stands after such a turn, whatever it said on the way. answered: a person
// wrote to the agent since, so a question in text is no longer open. It is read back from end; from holds what a
// rollout says on its first line only. text is "" when nothing is found within standingReach.
//
// It goes line by line, as a bot woken by events can have many quiet turns in a row, and parses only what was said:
// nearly all of those turns is what their tools gave back.
func StandingWords(f io.ReaderAt, end int64, from transcript.Meta) (text string, at time.Time, answered bool) {
	if f == nil || end <= 0 {
		return "", time.Time{}, false
	}
	quiet := false // inside a quiet turn, whose words are passed over up to its start
	linesBack(f, end, max(end-standingReach, 0), standingBlock, func(line []byte) bool {
		line = bytes.TrimPrefix(line, utf8BOM)
		m := from
		switch kind := kindOf(line); {
		case kind == turnLine:
			quiet = false
		case kind == inputLine:
			quiet = quiet && m.Codex // a Claude turn starts with its message, a Codex one before it
			answered = answered || slices.ContainsFunc(transcript.ParseLine(0, line, &m), byOwner)
		case kind == steerLine:
			answered = answered || slices.ContainsFunc(transcript.ParseLine(0, line, &m), byOwner)
		case kind == replyLine:
			items := transcript.ParseLine(0, line, &m)
			if m.QuietEnd {
				quiet = true
			} else if !quiet && m.LastText != "" {
				text = m.LastText
				if i := slices.IndexFunc(items, byAgent); i >= 0 {
					at = items[i].TS
				}
				return false
			}
		}
		return true
	})
	return text, at, answered
}

// byAgent: words of the agent's, or a page it showed, which can be all of a reply.
func byAgent(it proto.Item) bool {
	return it.Role == "assistant" && (it.Kind == proto.KindText || it.Kind == proto.KindVisualization)
}

// byOwner: a message a person typed: not a run's, a notice, another agent's, or a tool's result.
func byOwner(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && it.ToolUseID == "" && it.From == "" && it.Source == nil
}

// lineKind is what a line is to StandingWords.
type lineKind struct{ is string }

var (
	otherLine = lineKind{}
	replyLine = lineKind{"reply"} // can hold a text of the agent's
	inputLine = lineKind{"input"} // a message to the agent
	steerLine = lineKind{"steer"} // one taken in while a Claude turn ran
	turnLine  = lineKind{"turn"}  // a Codex turn's start
)

func kindOf(line []byte) lineKind {
	has := func(s string) bool { return bytes.Contains(line, []byte(s)) }
	switch {
	case has(`"type":"AgentMessage"`):
		return replyLine
	case has(`"type":"UserMessage"`):
		return inputLine
	case has(`"type":"task_started"`):
		return turnLine
	case has(`"isSidechain":true`):
		return otherLine
	case has(`"type":"assistant"`):
		if has(`"type":"text"`) {
			return replyLine
		}
	case has(`"type":"user"`):
		if !has(`"tool_result"`) && !notAPrompt(line) {
			return inputLine
		}
	case has(`"queued_command"`):
		return steerLine
	}
	return otherLine
}

// linesBack gives visit the lines of f that end between floor and end, the last first, until it returns false, reading
// a block at a time. A line is good until the next call. An empty one, and one longer than standingLineMost, is passed
// over.
func linesBack(f io.ReaderAt, end, floor, size int64, visit func(line []byte) bool) {
	if f == nil || visit == nil || end <= floor || size <= 0 {
		return
	}
	buf := make([]byte, size)
	var rest []byte // the end of the line the block before starts in
	passing := false
	for end > floor {
		start := max(end-size, floor)
		block := buf[:end-start]
		if n, _ := f.ReadAt(block, start); n < len(block) {
			return
		}
		for {
			i := bytes.LastIndexByte(block, '\n')
			if i < 0 {
				break
			}
			line := block[i+1:]
			if len(rest) > 0 {
				line = append(slices.Clone(line), rest...)
				rest = rest[:0]
			}
			if !passing && len(line) > 0 && !visit(line) {
				return
			}
			passing, block = false, block[:i]
		}
		if passing = passing || len(rest)+len(block) > standingLineMost; passing {
			rest = rest[:0]
		} else {
			rest = append(slices.Clone(block), rest...)
		}
		end = start
	}
	if floor == 0 && !passing && len(rest) > 0 {
		visit(rest)
	}
}
