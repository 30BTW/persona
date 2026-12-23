package codexapptest

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// EditWaits models what a queued settings edit waits for (#39558). It is written from the rule, not from the node's
// code, so a property test can compare the two after every step. A step "+x" starts x, "-x" ends it, "only:x" ends
// everything but the background terminal and starts x, and "mode:m" has the edit ask for permission mode m.
type EditWaits struct {
	Codex bool
	Mode  string
	on    map[string]bool
}

const (
	terminal   = "terminal"    // a background terminal, or a background task of Claude Code
	dead       = "dead"        // the process has exited
	replaced   = "replaced"    // the conversation has another process by now
	newProcess = "new process" // a routine's read-only tools: only a read-only mode keeps the process
)

var (
	codexHolds        = []string{"turn", "question"}
	processHolds      = []string{"busy", "compaction", "manual", "release", "held message", "control"}
	conversationHolds = []string{"card", "live question", "hook", "recovery"}
)

// EditHolds are what defers an edit on a Codex conversation whether or not a terminal is listed.
func EditHolds() []string { return slices.Concat(codexHolds, processHolds, conversationHolds) }

// Examples are the shortest sequences a property run found when one check was taken out of the node's code.
func (w EditWaits) Examples() [][]string {
	if !w.Codex {
		return [][]string{{"+terminal"}}
	}
	return [][]string{
		{"+terminal"},
		{"+terminal", "+control"},
		{"+terminal", "+release"},
		{"+terminal", "+dead"},
		{"+terminal", "+new process", "mode:default"},
		{"+compaction"},
		{"+question"},
		{"+recovery"},
		{"+replaced"},
	}
}

// Lasting makes a switch, turned on and off as often as asked, of something that starts and ends once.
func Lasting(start func() (end func())) func(on bool) {
	var end func()
	return func(on bool) {
		if on && end == nil {
			end = start()
		} else if !on && end != nil {
			end()
			end = nil
		}
	}
}

// Steps are the steps the conversation can take.
func (w EditWaits) Steps() []string {
	names := slices.Concat([]string{terminal, dead, replaced}, processHolds, conversationHolds)
	if w.Codex {
		names = slices.Concat(names, codexHolds, []string{newProcess})
	}
	steps := []string{"mode:"}
	for _, name := range names {
		steps = append(steps, "+"+name, "-"+name, "only:"+name)
	}
	for _, mode := range proto.PermissionModes {
		steps = append(steps, "mode:"+mode)
	}
	return steps
}

func (w *EditWaits) Step(step string) {
	if mode, ok := strings.CutPrefix(step, "mode:"); ok {
		w.Mode = mode
		return
	}
	if name, ok := strings.CutPrefix(step, "only:"); ok {
		w.on = map[string]bool{terminal: w.on[terminal], name: true}
		return
	}
	if w.on == nil {
		w.on = map[string]bool{}
	}
	w.on[step[1:]] = step[0] == '+'
}

func (w EditWaits) On(name string) bool { return w.on[name] }

// Working is whether the conversation is working, for everything but a queued edit: with its process, or asked
// without one.
func (w EditWaits) Working(process bool) bool {
	return slices.ContainsFunc(conversationHolds, w.On) ||
		process && (w.on[terminal] || slices.ContainsFunc(slices.Concat(codexHolds, processHolds), w.On))
}

// Deferred is whether a queued edit waits. A live Codex process's terminal alone does not make it wait, unless the
// mode asked for needs a new process, which would end the terminal.
func (w EditWaits) Deferred() bool {
	if w.on[replaced] {
		return true
	}
	if !w.Codex || w.on[dead] || w.on[newProcess] && w.Mode != "" && w.Mode != proto.ModePlan {
		return w.Working(true)
	}
	return slices.ContainsFunc(EditHolds(), w.On)
}
