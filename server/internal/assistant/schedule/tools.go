package schedule

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
)

// ToolPorts are what the schedule's tools ask of the parts that own the answer: the dispatch policy, the tool surface,
// the conversations' spaces and the dashboards.
type ToolPorts = toolPorts

type toolPorts struct {
	// Limited refuses a conversation the dispatch policy keeps from changing the schedule.
	Limited func(ctx context.Context, machine, self string) error
	// Compact says whether the conversation has the compact surface, whose schedule_routine also takes follow-ups;
	// FollowupAllowed whether it may schedule one.
	Compact         func(ctx context.Context, machine, self string) bool
	FollowupAllowed func(ctx context.Context, machine, self string) bool
	// ListScope is the caller's space and the scope its arguments ask for, as every list tool reads them.
	ListScope func(ctx context.Context, self string, args json.RawMessage) (string, spaceprofile.ListScope, error)
	// CallerSpace is the conversation's space, "" when it has none or is not known.
	CallerSpace func(ctx context.Context, self string) string
	// WritablePage refuses a conversation that may not write the dashboard.
	WritablePage func(ctx context.Context, machine, self, page string) error
}

// scheduleTools are the schedule's tools in the order the assistant lists them. A tool's description and schema are in
// internal/prompts; the checks every call passes first are package assistant's.
var scheduleTools = []struct {
	name   string
	answer func(m toolModule, ctx context.Context, machine, self string, args json.RawMessage) (string, error)
}{
	{"schedule_followup", toolModule.followup},
	{"schedule_routine", toolModule.routine},
	{"schedule_state_set", toolModule.stateSet},
	{ScheduleRunQuietTool, toolModule.runQuiet},
	{"delete_routine", toolModule.deleteRoutine},
	{"list_followups", toolModule.list},
	{"cancel_followup", toolModule.cancelFollowup},
}

// ToolNames are the names of the schedule's tools, in the order the assistant lists them.
func ToolNames() []string {
	names := make([]string, 0, len(scheduleTools))
	for _, t := range scheduleTools {
		names = append(names, t.name)
	}
	return names
}

type toolModule struct {
	c     *Component
	ports toolPorts
}

// NewToolModule is the kernel module that answers c's tools.
func NewToolModule(c *Component, ports ToolPorts) seam.Module { return toolModule{c: c, ports: ports} }

func (toolModule) Name() seam.ModuleName { return seam.NewModuleName("schedule-tools") }

func (m toolModule) Register(k seam.Kernel) {
	for _, t := range scheduleTools {
		k.Tool(seam.NewTool(t.name, func(ctx context.Context, args json.RawMessage) (string, error) {
			machine, self := platform.ToolCallerFromContext(ctx)
			return t.answer(m, ctx, machine, self, args)
		}))
	}
}

func (m toolModule) stateSet(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return m.c.ToolScheduleStateSet(ctx, machine, self, args)
}

func (m toolModule) runQuiet(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return m.c.ToolScheduleRunQuiet(ctx, machine, self, args)
}

func (m toolModule) list(ctx context.Context, _, self string, args json.RawMessage) (string, error) {
	callerSpace, scope, err := m.ports.ListScope(ctx, self, args)
	if err != nil {
		return "", err
	}
	return m.c.DescribeScheduleScope(ctx, callerSpace, scope), nil
}

// followup and routine first ask the dispatch policy: a conversation it limits may not change the schedule, since a new
// or changed task could alter its own class or open another run.
func (m toolModule) followup(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	if err := m.ports.Limited(ctx, machine, self); err != nil {
		return "", err
	}
	return m.c.ToolScheduleFollowup(ctx, machine, self, args)
}

func (m toolModule) routine(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	if err := m.ports.Limited(ctx, machine, self); err != nil {
		return "", err
	}
	if m.ports.Compact(ctx, machine, self) {
		return m.c.ToolSOTARoutine(ctx, machine, self, args, m.ports.FollowupAllowed(ctx, machine, self))
	}
	return m.c.ToolScheduleRoutine(ctx, machine, self, args)
}

func (m toolModule) deleteRoutine(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return m.remove(ctx, machine, self, "delete_routine", args, "Deleted.")
}

func (m toolModule) cancelFollowup(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return m.remove(ctx, machine, self, "cancel_followup", args, "Cancelled.")
}

// remove deletes the task args name and answers done. A conversation the policy limits may not delete its own scheduled
// task either, one of another space needs the owner's word, and a dashboard's routine goes only with the dashboard's
// own right to write.
func (m toolModule) remove(ctx context.Context, machine, self, tool string, args json.RawMessage, done string) (string, error) {
	if err := m.ports.Limited(ctx, machine, self); err != nil {
		return "", err
	}
	var a struct{ ID string }
	_ = json.Unmarshal(args, &a)
	if err := m.c.ScheduleTaskAccess(ctx, machine, self, m.ports.CallerSpace(ctx, self), a.ID, tool, args); err != nil {
		return "", err
	}
	if task, ok := m.c.PeekTask(ctx, a.ID); ok && task.PageID != "" {
		if err := m.ports.WritablePage(ctx, machine, self, task.PageID); err != nil {
			return "", err
		}
	}
	ok, err := m.c.DeleteTaskFrom(ctx, a.ID, self) // this conversation may ask for it again (scheduleOwn)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("no task %q", a.ID)
	}
	return done, nil
}
