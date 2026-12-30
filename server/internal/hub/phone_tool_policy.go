package hub

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/hub/taskcaps/phonefallback"
)

// defaultModuleState reads the default manager's live hello once for the module gates.
func (h *Hub) defaultModuleState() taskcaps.ModuleState {
	_, manager, online, _ := h.defaultManagerFeaturesState()
	return h.moduleStateOf(manager, online)
}

func (h *Hub) moduleStateOf(manager busPresence, online bool) taskcaps.ModuleState {
	return taskcaps.NewModuleState(
		online,
		manager.Capabilities,
		h.managerModuleFeatures(manager),
		taskcaps.ModulesAnnounced(manager.Features),
	)
}

// phoneIPadOnlyAnswer is the declared immediate answer for an iPad-skipping tool when only an iPad is connected and
// no other phone is known. It returns handled=false for ordinary tools or when another phone exists.
func (h *Hub) phoneIPadOnlyAnswer(tool string) (assistantwire.PhoneCallResponse, bool) {
	policy, ok := taskcaps.PhoneToolPolicyFor(tool)
	if !ok {
		return assistantwire.PhoneCallResponse{}, false
	}
	ipad, only := h.onlyIPadConnected()
	return phonefallback.IPadOnlyResponse(policy, tool, ipad, only)
}
