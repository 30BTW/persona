package main

import (
	"slices"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

const workspaceAction = "workspace.open"

// One stable object joins the overview pages into the same conversation. Its
// key carries no health data or space selector. The host verifies the claim.
const workspaceObject = wire.WorkspaceObjectRef("obj_9ee5fb38c5e2216e7263f928978c1eee")

func offersWorkspace(req *ext.UIRequest, state string) bool {
	if req.Contribution != homeUI || !slices.Contains(req.ConversationPresentations, wire.WorkspacePresentationPanel) {
		return false
	}
	route, err := healthapi.ParseRoute(state)
	if err != nil {
		return false
	}
	switch route.Area {
	case healthapi.AreaHome:
		return true
	case healthapi.AreaIntake, healthapi.AreaStrength:
		return areaAtRoot(route, state)
	default:
		return false
	}
}

func addWorkspaceButton(view *wire.View, req *ext.UIRequest) {
	if len(view.Sections) == 0 || !offersWorkspace(req, view.State) {
		return
	}
	summary := &view.Sections[0]
	summary.Items = append(summary.Items, wire.Component{
		Type:   "button",
		Key:    workspaceAction,
		Title:  text(req.Locale, "workspace.open"),
		Action: &wire.Action{ID: workspaceAction},
	})
}

func openWorkspace(req *ext.UIRequest) *wire.ActionResult {
	if !offersWorkspace(req, req.State) {
		return &wire.ActionResult{Toast: text(req.Locale, "toast.unknown_action")}
	}
	return &wire.ActionResult{Conversation: &wire.ConversationIntent{
		Scope:        "health",
		ObjectRef:    workspaceObject,
		Presentation: wire.WorkspacePresentationPanel,
	}}
}
