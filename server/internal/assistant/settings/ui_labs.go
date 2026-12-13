package settings

import "github.com/nwverse/persona/server/internal/assistantwire"

// UILabsChanged distinguishes an explicit opt-out from an unset preference.
func UILabsChanged(before, after assistantwire.UILabs) bool {
	a, b := before.FocusedDirections, after.FocusedDirections
	return a != b && (a == nil || b == nil || *a != *b)
}

// PatchUILabs checks the device's last read inside the settings transaction.
func PatchUILabs(current *assistantwire.UILabs, patch assistantwire.UILabs, expected map[string]*bool, resetFocus bool) error {
	if patch.FocusedDirections == nil && !resetFocus {
		return nil
	}
	if want, ok := expected["focused_directions"]; ok && UILabsChanged(*current, assistantwire.UILabs{FocusedDirections: want}) {
		return ErrLabsConflict
	}
	current.FocusedDirections = patch.FocusedDirections
	return nil
}
