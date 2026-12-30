package main

import (
	"maps"
	"slices"
	"strings"
)

// historyReason is why something happened in the history import (a stop, a pause, a slowdown, the end of a run): a
// code and its arguments, kept as they are in STOP, status.json and the log, and put into words only when a person
// reads it (assistant-kb_history.reason_<code>, in their language). Args hold only codes, numbers, method names and
// chat hashes; Text is words that came from a person (kb_history_stop, a STOP written by hand) or from the source
// itself (Pace.Reason), shown as they are and never written to the log.
type historyReason struct {
	Code string            `json:"code,omitempty"`
	Args map[string]string `json:"args,omitempty"`
	Text string            `json:"text,omitempty"`
}

// reason is a historyReason of code with args given as key, value pairs.
func NewReason(code string, kv ...string) historyReason {
	r := historyReason{Code: code}
	for i := 0; i+1 < len(kv); i += 2 {
		if r.Args == nil {
			r.Args = map[string]string{}
		}
		r.Args[kv[i]] = kv[i+1]
	}
	return r
}

// String is the reason for the server's own log: its code and arguments, never Text.
func (r historyReason) String() string {
	var b strings.Builder
	b.WriteString(r.Code)
	for _, k := range slices.Sorted(maps.Keys(r.Args)) {
		b.WriteString(" " + k + "=" + r.Args[k])
	}
	return b.String()
}

// logged is the reason as the import's log keeps it: without Text.
func (r historyReason) logged() historyReason {
	r.Text = ""
	return r
}
