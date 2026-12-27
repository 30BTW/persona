package hub

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/hub/taskcaps/phonefallback"
	"github.com/nwverse/persona/server/internal/prompts"
)

func isPhoneHealthTool(name string) bool { return taskcaps.IsPhoneHealthTool(name) }

// phoneToolSkipsIPad reports whether tool never goes to an iPad, which has no Health data, and prefers an iPhone.
func phoneToolSkipsIPad(tool string) bool { return isPhoneHealthTool(tool) }

func (h *Hub) healthModuleDisabled() bool {
	m, online, _ := h.defaultManagerFeaturesState(h.defaultOwner(context.Background()))
	return !taskcaps.HealthModuleAllowed(online, m.Capabilities, h.managerModuleFeatures(m))
}

// healthNoIPhone is the answer to a Health/workout call when only an iPad is connected and no other phone is known. A
// paired iPhone that is offline gives none: the caller then reports that iPhone's wake failure instead.
func (h *Hub) healthNoIPhone(tool string) (assistantwire.PhoneCallResponse, bool) {
	if !isPhoneHealthTool(tool) {
		return assistantwire.PhoneCallResponse{}, false
	}
	ipad, only := h.onlyIPadConnected()
	if !only {
		return assistantwire.PhoneCallResponse{}, false
	}
	return phonefallback.NoIOSDeviceResponse(prompts.RenderPhoneHealthNoIOSDevice(prompts.PhoneHealthNoIOSDevice{Device: ipad, Tool: tool})), true
}
