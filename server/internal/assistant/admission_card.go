package assistant

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
)

// What the approval card says when assistant.admission is replaced: one line per line of the gate that changes, the
// old value and the new one in words. The card is all the user reads before allowing the change, so it names what each
// number bounds and on which computer, shows a value that is not set as the line it falls back to, and is not clipped.
// The setting itself stays under the card's "Show input".

// admissionLines are the resolved lines of one setting that do not depend on a name.
type admissionLines struct {
	gate, load, direction  admissionline.CardSide
	swap                   admissionline.CardSide
	memory, working        admissionline.CardSide
	hubMemory, hubWorking  admissionline.CardSide
	freeDisk               admissionline.CardSide
	runtimeBusyWait        admissionline.CardSide
	machines               map[string]MachineAdmission
	byDirection, byProject map[string]int
	groups                 map[string]models.LauncherGroup // by trimmed name
	hubMachine             string
	lang                   i18n.Lang
}

func resolveAdmissionLines(l i18n.Lang, cfg AdmissionSettings, hubMachine string) admissionLines {
	builtIn := func(value string) admissionline.CardSide { return admissionline.CardBuiltIn(l, value) }
	directionDefault := builtIn(i18n.T(l, "assistant-settings_tool.admission_unlimited"))
	if admissionDirectionCap > 0 {
		directionDefault = builtIn(strconv.Itoa(admissionDirectionCap))
	}
	v := admissionLines{
		gate:        builtIn(i18n.T(l, "assistant-settings_tool.on")),
		load:        admissionline.CardLoadSide(cfg.LoadPerCore, builtIn(admissionline.CardLoadText(admissionLoadPerCore))),
		swap:        admissionline.CardSwapSide(cfg.MaxSwapPercent, builtIn(admissionline.CardSwapText(admissionMaxSwapPercent))),
		direction:   admissionline.CardCountSide(cfg.DirectionCap, directionDefault),
		memory:      admissionline.CardBytesSide(cfg.MinMemoryBytes, admissionline.CardBuiltInBytes(l, admissionMinMemoryBytes)),
		working:     admissionline.CardCountSide(cfg.MaxClaudeProcs, builtIn(strconv.Itoa(admissionMaxClaudeProcs))),
		hubMemory:   admissionline.CardBytesSide(cfg.HubMinMemoryBytes, admissionline.CardBuiltInBytes(l, admissionHubMinMemory)),
		hubWorking:  admissionline.CardCountSide(cfg.HubMaxClaudeProcs, builtIn(strconv.Itoa(admissionHubMaxClaudeProcs))),
		freeDisk:    admissionline.CardBytesSide(cfg.MinFreeDiskBytes, admissionline.CardAbsent(i18n.T(l, "assistant-settings_tool.admission_disk_none"))),
		machines:    cfg.Machines,
		byDirection: cfg.DirectionCapByDirection,
		byProject:   cfg.DirectionCapByProject,
		groups:      map[string]models.LauncherGroup{},
		hubMachine:  hubMachine,
		lang:        l,
	}
	v.runtimeBusyWait = admissionline.CardCountSide(cfg.RuntimeBusyMaxWaitMinutes, builtIn(strconv.Itoa(int(runtimeBusyMaxWaitDefault/time.Minute))))
	if cfg.Enabled != nil {
		v.gate = admissionline.CardOwn(i18n.T(l, "assistant-settings_tool.on"))
		if !*cfg.Enabled {
			v.gate = admissionline.CardOwn(i18n.T(l, "assistant-settings_tool.off"))
		}
	}
	for _, g := range cfg.LauncherGroups {
		v.groups[strings.TrimSpace(g.Name)] = g
	}
	return v
}

// machine is one computer's four lines. A line its entry does not set follows limitsFor: the hub's computer takes the
// hub lines for memory and working Agents, every other computer the general ones, and load and swap are general
// everywhere.
func (v admissionLines) machine(id string) (memory, working, load, swap admissionline.CardSide) {
	over := v.machines[id]
	memoryFrom, workingFrom := v.memory.AsGeneral(v.lang), v.working.AsGeneral(v.lang)
	if id == v.hubMachine && id != "" {
		memoryFrom, workingFrom = v.hubMemory.AsHub(v.lang), v.hubWorking.AsHub(v.lang)
	}
	return admissionline.CardBytesSide(over.MinMemoryBytes, memoryFrom), admissionline.CardCountSide(over.MaxClaudeProcs, workingFrom),
		admissionline.CardLoadSide(over.LoadPerCore, v.load.AsGeneral(v.lang)),
		admissionline.CardSwapSide(over.MaxSwapPercent, v.swap.AsGeneral(v.lang))
}

// machineDisk is one computer's free-disk line: its own, or the line for every computer.
func (v admissionLines) machineDisk(id string) admissionline.CardSide {
	return admissionline.CardBytesSide(v.machines[id].MinFreeDiskBytes, v.freeDisk.AsGeneral(v.lang))
}

// projectCap is one project's own cap. A project the setting does not name takes the cap for every direction.
func (v admissionLines) projectCap(project string) admissionline.CardSide {
	if cap, ok := v.byProject[project]; ok && cap > 0 {
		return admissionline.CardOwn(strconv.Itoa(cap))
	}
	return v.direction.AsEveryDirection(v.lang)
}

// directionCap is one direction's own cap. A direction the setting does not name takes its task's project cap when the
// setting carries any (directionCap), so only without project caps is there one number to show for it.
func (v admissionLines) directionCap(direction string) admissionline.CardSide {
	if cap, ok := v.byDirection[direction]; ok && cap > 0 {
		return admissionline.CardOwn(strconv.Itoa(cap))
	}
	if len(v.byProject) > 0 {
		return admissionline.CardAbsent(i18n.T(v.lang, "assistant-settings_tool.admission_own_none"))
	}
	return v.direction.AsEveryDirection(v.lang)
}

// group is one launcher group's cap, members and quota pool; a group the setting does not name has none of them.
func (v admissionLines) group(name string) (cap, launchers, pool admissionline.CardSide) {
	none := admissionline.CardAbsent(i18n.T(v.lang, "assistant-settings_tool.none"))
	g, ok := v.groups[name]
	if !ok {
		return none, none, none
	}
	// Two lists are told apart as the setting stores them, quoted, white space included, while the card writes each
	// name on one line.
	members, written := make([]string, 0, len(g.Launchers)), make([]string, 0, len(g.Launchers))
	for _, launcher := range g.Launchers {
		members = append(members, oneLine(launcher))
		written = append(written, strconv.Quote(launcher))
	}
	cap = admissionline.CardOwn(strconv.Itoa(g.Cap))
	launchers = admissionline.CardOwnExact(strings.Join(members, ", "), strings.Join(written, ", "))
	pool = none
	if g.QuotaPool != nil {
		pool = admissionline.CardOwn(i18n.T(v.lang, "assistant-settings_tool.admission_pool",
			i18n.Args{"source": i18n.Verbatim(g.QuotaPool.Source), "provider": g.QuotaPool.Provider}))
	}
	return cap, launchers, pool
}

// admissionChangeCard is the card's text in l for replacing before with after. hubMachine is the computer the hub lines
// apply to. Names are listed in sorted order: the card is rebuilt when it is answered and must read the same.
func admissionChangeCard(l i18n.Lang, before, after AdmissionSettings, hubMachine string) string {
	was, now := resolveAdmissionLines(l, before, hubMachine), resolveAdmissionLines(l, after, hubMachine)
	var lines []string
	line := func(what string, was, now admissionline.CardSide) {
		if was.Changed(now) {
			before, after := admissionline.CardSidesShown(l, was, now)
			lines = append(lines, i18n.T(l, "assistant-settings_tool.admission_line",
				i18n.Args{"what": what, "before": before, "after": after}))
		}
	}
	both := func(a, b []string) []string {
		names := append(slices.Clone(a), b...)
		slices.Sort(names)
		return slices.Compact(names)
	}

	line(i18n.T(l, "assistant-settings_tool.admission_gate"), was.gate, now.gate)
	line(i18n.T(l, "assistant-settings_tool.admission_load"), was.load, now.load)
	line(i18n.T(l, "assistant-settings_tool.admission_swap"), was.swap, now.swap)
	line(i18n.T(l, "assistant-settings_tool.admission_memory"), was.memory, now.memory)
	line(i18n.T(l, "assistant-settings_tool.admission_working"), was.working, now.working)
	line(i18n.T(l, "assistant-settings_tool.admission_hub_memory"), was.hubMemory, now.hubMemory)
	line(i18n.T(l, "assistant-settings_tool.admission_hub_working"), was.hubWorking, now.hubWorking)
	line(i18n.T(l, "assistant-settings_tool.admission_disk"), was.freeDisk, now.freeDisk)
	line(i18n.T(l, "assistant-settings_tool.admission_runtime_busy_wait"), was.runtimeBusyWait, now.runtimeBusyWait)
	for _, id := range both(slices.Collect(maps.Keys(was.machines)), slices.Collect(maps.Keys(now.machines))) {
		wasMemory, wasWorking, wasLoad, wasSwap := was.machine(id)
		nowMemory, nowWorking, nowLoad, nowSwap := now.machine(id)
		machine := i18n.Args{"machine": admissionline.CardName(id)}
		line(i18n.T(l, "assistant-settings_tool.admission_machine_memory", machine), wasMemory, nowMemory)
		line(i18n.T(l, "assistant-settings_tool.admission_machine_working", machine), wasWorking, nowWorking)
		line(i18n.T(l, "assistant-settings_tool.admission_machine_load", machine), wasLoad, nowLoad)
		line(i18n.T(l, "assistant-settings_tool.admission_machine_swap", machine), wasSwap, nowSwap)
		line(i18n.T(l, "assistant-settings_tool.admission_machine_disk", machine), was.machineDisk(id), now.machineDisk(id))
	}
	line(i18n.T(l, "assistant-settings_tool.admission_direction"), was.direction, now.direction)
	for _, key := range both(slices.Collect(maps.Keys(was.byDirection)), slices.Collect(maps.Keys(now.byDirection))) {
		line(i18n.T(l, "assistant-settings_tool.admission_direction_named", i18n.Args{"name": admissionline.CardName(key)}),
			was.directionCap(key), now.directionCap(key))
	}
	for _, key := range both(slices.Collect(maps.Keys(was.byProject)), slices.Collect(maps.Keys(now.byProject))) {
		line(i18n.T(l, "assistant-settings_tool.admission_direction_project", i18n.Args{"name": admissionline.CardName(key)}),
			was.projectCap(key), now.projectCap(key))
	}
	for _, name := range both(slices.Collect(maps.Keys(was.groups)), slices.Collect(maps.Keys(now.groups))) {
		wasCap, wasLaunchers, wasPool := was.group(name)
		nowCap, nowLaunchers, nowPool := now.group(name)
		group := i18n.Args{"name": admissionline.CardName(name)}
		line(i18n.T(l, "assistant-settings_tool.admission_group_cap", group), wasCap, nowCap)
		line(i18n.T(l, "assistant-settings_tool.admission_group_launchers", group), wasLaunchers, nowLaunchers)
		line(i18n.T(l, "assistant-settings_tool.admission_group_pool", group), wasPool, nowPool)
	}
	if len(lines) == 0 {
		lines = append(lines, i18n.T(l, "assistant-settings_tool.admission_same_lines"))
	}
	return i18n.T(l, "assistant-settings_tool.change_admission", i18n.Args{"lines": i18n.Verbatim(strings.Join(lines, "\n"))})
}
