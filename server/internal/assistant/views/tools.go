package views

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// viewTools are the live cards' and the dashboards' tools in the order the assistant lists them. A tool's description
// and schema are in internal/prompts; the checks every call passes first are package assistant's.
var viewTools = []struct {
	name   string
	answer func(c *Component, ctx context.Context, machine, self, name string, args json.RawMessage) (string, error)
}{
	{"view_show", (*Component).ToolView},
	{"view_update", (*Component).ToolView},
	{"view_get", (*Component).ToolView},
	{PageToolName, (*Component).answerPage},
}

// ToolNames are the names of the views' tools, in the order the assistant lists them.
func ToolNames() []string {
	names := make([]string, 0, len(viewTools))
	for _, t := range viewTools {
		names = append(names, t.name)
	}
	return names
}

type toolModule struct{ c *Component }

// NewToolModule is the kernel module that answers c's tools.
func NewToolModule(c *Component) seam.Module { return toolModule{c: c} }

func (toolModule) Name() seam.ModuleName { return seam.NewModuleName("view-tools") }

func (m toolModule) Register(k seam.Kernel) {
	for _, t := range viewTools {
		k.Tool(seam.NewTool(t.name, func(ctx context.Context, args json.RawMessage) (string, error) {
			machine, self := platform.ToolCallerFromContext(ctx)
			return t.answer(m.c, ctx, machine, self, t.name, args)
		}))
	}
}

func (c *Component) answerPage(ctx context.Context, machine, self, _ string, args json.RawMessage) (string, error) {
	return c.ToolPage(ctx, machine, self, args)
}

// RoutinePageWritable refuses conversation self on machine when it may not write the dashboard a routine keeps up to
// date. A process without the dashboards' store has none to protect.
func (c *Component) RoutinePageWritable(ctx context.Context, machine, self, page string) error {
	st, ok := c.PageStore()
	if !ok {
		return nil
	}
	caller, err := c.PageCallerOf(ctx, machine, self, false)
	if err != nil {
		return err
	}
	_, err = c.WritablePage(ctx, st, caller, page)
	return err
}
