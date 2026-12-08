package node

import (
	"slices"
	"strings"
)

// restartWhy is why a send to an assistant conversation starts its process instead of writing into the live one, for
// the node log: a cold start in the log says what caused it. Each reason is a short fixed word, never content:
// dead (the process had exited), execution (launcher, model or effort changed), mode (a start-only permission mode),
// instructions, tools (a supervision round's tool set), tool_search, categories (stricter information categories),
// recovery (a model recovery's restart), refusal_heal (a refused turn pruned from the transcript), cache_warm,
// rewind, supervision_round. None means no process was running: never started, reclaimed when idle, or gone with an
// earlier node.
type restartWhy []string

// add notes reason once.
func (w *restartWhy) add(reason string) {
	if !slices.Contains(*w, reason) {
		*w = append(*w, reason)
	}
}

// when notes reason if cond holds.
func (w *restartWhy) when(cond bool, reason string) {
	if cond {
		w.add(reason)
	}
}

func (w restartWhy) String() string {
	if len(w) == 0 {
		return "none running"
	}
	return strings.Join(w, ",")
}
