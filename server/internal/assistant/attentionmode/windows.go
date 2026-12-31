package attentionmode

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func validCardDepths(cards *assistantwire.CardDepths) bool {
	if cards == nil {
		return true
	}
	if len(*cards) > 32 {
		return false
	}
	for ref, depth := range *cards {
		if ref == "" || len(ref) > 256 || depth == "" || assistantwire.ValidateDepth(depth) != nil {
			return false
		}
	}
	return true
}

func ValidWindows(windows *assistantwire.DigestWindows) bool {
	if windows == nil {
		return true
	}
	if len(*windows) > 16 {
		return false
	}
	for _, w := range *windows {
		if w.Depth == "" || assistantwire.ValidateDepth(w.Depth) != nil || w.Start == w.End {
			return false
		}
		for _, v := range []string{w.Start, w.End} {
			at, err := time.Parse("15:04", v)
			if err != nil || at.Format("15:04") != v {
				return false
			}
		}
	}
	return true
}

// DigestDepths selects optional summary rows only. Push delivery and escalation remain independent.
func DigestDepths(a assistantwire.Attention, local time.Time) map[string]bool {
	enabled := map[string]bool{}
	a = a.Effective(local)
	if a.Windows == nil || !ValidWindows(a.Windows) || a.Mode == assistantwire.AttentionQuiet {
		return enabled
	}
	clock := local.Format("15:04")
	for _, w := range *a.Windows {
		if a.Mode == assistantwire.AttentionFragment && w.Depth != assistantwire.DepthQuick ||
			a.Mode == assistantwire.AttentionImmersive && w.Depth != assistantwire.DepthDeep {
			continue
		}
		inside := clock >= w.Start && clock < w.End
		if w.Start > w.End {
			inside = clock >= w.Start || clock < w.End
		}
		if inside {
			enabled[w.Depth] = true
		}
	}
	return enabled
}
