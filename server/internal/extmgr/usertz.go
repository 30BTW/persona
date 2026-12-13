package extmgr

import (
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// userLocation is the user's time zone, else this machine's: also without a manager (h nil), as in a view built by a
// unit test, where the user's zone is not known either.
func (h *Manager) userLocation() *time.Location {
	if h == nil {
		return time.Local
	}
	if tz := h.userTZName(); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.Local
}

// userTZName is the user's zone by name, "" when not known.
func (h *Manager) userTZName() string {
	if h.opts.Timezone != nil {
		return h.opts.Timezone()
	}
	return ""
}

func (h *Manager) runtimeInfo() extension.HubInfo {
	info := extension.HubInfo{Timezone: h.userLocation().String()}
	if h == nil {
		return info
	}
	info.Locale = string(h.userLang())
	if hello := h.hello.Load(); hello != nil {
		if hello.NotifyOccurrences {
			info.Capabilities = []string{"notify_occurrences"}
		} else {
			info.Capabilities = []string{"notify_compat"}
		}
	}
	return info
}
