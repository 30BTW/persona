package assistant

import "time"

// W123RoundMinClaude is the first Claude Code version supporting
// --resume-session-at.
var W123RoundMinClaude = [3]int{2, 1, 322}

// W123RoundToolSet is the PERSONA_TOOL_SET a supervision round asks for.
const W123RoundToolSet = "supervise"

// W123RoundBuiltinTools are the built-in tools a supervision round gets.
const W123RoundBuiltinTools = "Bash,Read,Write,Skill,ToolSearch"

// Round decision outcomes, matching the root answer context/why values.
const (
	W123RoundFresh          = "fresh"
	W123RoundKept           = "kept"
	W123RoundWhyBusy        = "busy"
	W123RoundWhyUnsupported = "unsupported"
	W123RoundWhyNoAnchor    = "no_anchor"
	W123RoundWhyStartFailed = "start_failed"
)

// W123RoundPoll is how often the all-tools wait looks again.
const W123RoundPoll = 50 * time.Millisecond

// W123RoundStopExitWait bounds how long a Stop-ended round process may take
// to exit after the wait began.
const W123RoundStopExitWait = 10 * time.Second
