package assembly

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/devicelist/machinetools"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repository/catalogtools"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/views"
)

// toolGroup is a package's tools and the central tool the list has them after. A new tool of a group is a line of its
// package's own table; nothing here or in package assistant names it.
type toolGroup struct {
	after string
	names func() []string
}

var toolGroups = []toolGroup{
	{"supervision_finish", schedule.ToolNames},
	{"save_place", machinetools.ToolNames},
	{"skill_import", func() []string { return slices.Concat(models.ToolNames(), catalogtools.ToolNames(), views.ToolNames()) }},
}

// ToolNames is the assistant's tool list: central, the names package assistant still lists itself, with each package's
// tools in the place they have always had. The order is part of the prompt cache's prefix.
func ToolNames(central []string) []string {
	out := make([]string, 0, len(central)+32)
	for _, name := range central {
		out = append(out, name)
		for _, g := range toolGroups {
			if g.after == name {
				out = append(out, g.names()...)
			}
		}
	}
	return out
}

// ToolComponents are the components whose tools RegisterTools registers.
type ToolComponents = toolComponents

type toolComponents struct {
	Schedule *schedule.Component
	Models   *models.Component
	Views    *views.Component
}

// RegisterTools registers the tools of the schedule, the computers, the models, the saved repositories and the views.
// Every check package assistant makes before a tool runs has passed when one of them is called.
func RegisterTools(reg *seam.Registry, c ToolComponents, schedulePorts schedule.ToolPorts, machinePorts machinetools.Ports,
	modelPorts models.ToolPorts, repositoryPorts catalogtools.Ports) {
	requirePorts("RegisterTools",
		portCheck{"Schedule", c.Schedule != nil},
		portCheck{"Models", c.Models != nil},
		portCheck{"Views", c.Views != nil},
		portCheck{"Schedule.Limited", schedulePorts.Limited != nil},
		portCheck{"Schedule.Compact", schedulePorts.Compact != nil},
		portCheck{"Schedule.FollowupAllowed", schedulePorts.FollowupAllowed != nil},
		portCheck{"Schedule.ListScope", schedulePorts.ListScope != nil},
		portCheck{"Schedule.CallerSpace", schedulePorts.CallerSpace != nil},
		portCheck{"Machines.Snapshots", machinePorts.Snapshots != nil},
		portCheck{"Machines.Recommend", machinePorts.Recommend != nil},
		portCheck{"Machines.Devices", machinePorts.Devices != nil},
		portCheck{"Machines.Redeployer", machinePorts.Redeployer != nil},
		portCheck{"Machines.Redeployed", machinePorts.Redeployed != nil},
		portCheck{"Models.Approval", modelPorts.Approval != nil},
		portCheck{"Models.Capture", modelPorts.Capture != nil},
		portCheck{"Models.Remove", modelPorts.Remove != nil},
		portCheck{"Models.ImportLauncher", modelPorts.ImportLauncher != nil},
		portCheck{"Models.AssistantMachine", modelPorts.AssistantMachine != nil},
		portCheck{"Models.WithDevices", modelPorts.WithDevices != nil},
		portCheck{"Repositories.Saved", repositoryPorts.Saved != nil},
		portCheck{"Repositories.Propose", repositoryPorts.Propose != nil},
		portCheck{"Repositories.CheckNew", repositoryPorts.CheckNew != nil},
		portCheck{"Repositories.Explain", repositoryPorts.Explain != nil},
		portCheck{"Repositories.Lang", repositoryPorts.Lang != nil},
		portCheck{"Repositories.NewCardID", repositoryPorts.NewCardID != nil},
		portCheck{"Repositories.CardWait", repositoryPorts.CardWait != nil},
		portCheck{"Repositories.Confirm", repositoryPorts.Confirm != nil},
	)
	schedulePorts.WritablePage = c.Views.RoutinePageWritable
	machinePorts.LaunchCatalog = c.Models.LaunchCatalog
	reg.Register(schedule.NewToolModule(c.Schedule, schedulePorts))
	reg.Register(machinetools.NewModule(machinePorts))
	reg.Register(models.NewToolModule(c.Models, modelPorts))
	reg.Register(catalogtools.NewModule(repositoryPorts))
	reg.Register(views.NewToolModule(c.Views))
}
