package extmgr

import "time"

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
