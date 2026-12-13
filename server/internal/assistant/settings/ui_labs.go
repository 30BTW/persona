package settings

import "github.com/nwverse/persona/server/internal/assistantwire"

// UILabsChanged distinguishes an explicit opt-out from an unset preference.
func UILabsChanged(before, after assistantwire.UILabs) bool {
	return before.TaskDetailTabs != after.TaskDetailTabs ||
		before.RPGRoleIcons != after.RPGRoleIcons ||
		assistantwire.LabChoiceOf(before.FocusedDirections) != assistantwire.LabChoiceOf(after.FocusedDirections)
}

// PatchUILabs checks the device's last read inside the settings transaction.
func PatchUILabs(current *assistantwire.UILabs, patch assistantwire.UILabs, expected map[string]*bool, resetFocus, resetTabs, resetIcons bool) error {
	// Only an explicit null accompanied by its last observed value requests a reset.
	writeFocus := patch.FocusedDirections != nil || resetFocus
	writeTabs := patch.TaskDetailTabs != assistantwire.LabUnset || resetTabs
	writeIcons := patch.RPGRoleIcons != assistantwire.LabUnset || resetIcons
	// Check all requested fields before applying any part of the patch.
	if want, ok := expected["focused_directions"]; ok && writeFocus &&
		assistantwire.LabChoiceOf(current.FocusedDirections) != assistantwire.LabChoiceOf(want) {
		return ErrLabsConflict
	}
	if want, ok := expected["task_detail_tabs"]; ok && writeTabs &&
		current.TaskDetailTabs != assistantwire.LabChoiceOf(want) {
		return ErrLabsConflict
	}
	if want, ok := expected["rpg_role_icons"]; ok && writeIcons &&
		current.RPGRoleIcons != assistantwire.LabChoiceOf(want) {
		return ErrLabsConflict
	}
	if writeFocus {
		current.FocusedDirections = patch.FocusedDirections
	}
	if writeTabs {
		current.TaskDetailTabs = patch.TaskDetailTabs
	}
	if writeIcons {
		current.RPGRoleIcons = patch.RPGRoleIcons
	}
	return nil
}
