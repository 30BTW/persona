// Package autohandoff decides whether the hub may replace a built-in extension with its official marketplace package
// without asking, and names why not. It is pure: the manager reads the facts and carries out the move.
//
//persona:layer library
package autohandoff

// Reasons why a built-in is not on its way to the official market (ExtensionView.MarketHandoff). With the states of a
// newer version they are the field's closed set.
const (
	Disabled        = "disabled"         // switched off: it waits until it is on again
	NotSaved        = "not_saved"        // no installation to continue unasked: it was uninstalled, or has no install time of its own
	ModuleOff       = "module_off"       // the module it belongs to is switched off
	HubJSON         = "hub_json"         // written in hub.json by hand: changed there only
	Manual          = "manual"           // its official package goes in only when the owner installs it
	BuiltinOnly     = "builtin_only"     // no market package may take its place
	NotOffered      = "not_offered"      // the official market is not registered, not read yet, or does not list it
	Blocked         = "blocked"          // its installation cannot be verified (identity conflict, failed migration, changed row)
	NeedsPermission = "needs_permission" // it asks for more than was granted
)

type facts struct {
	OptedIn        bool // the extension's StandardExtension.AutoHandoff
	Saved          bool // a SourceBuiltin row exists in the store
	Enabled        bool // the live extension is enabled
	Finalized      bool // InstalledAt and UpdatedAt are both set (not an uninstalled shell)
	BootstrapOK    bool // no bootstrap failure
	NoPendingGrant bool // no PendingBuiltin awaiting approval
	NotSuperseded  bool // no SupersedesPackage proxy row
	ModuleOn       bool // the module switch allows the module
	NotReadOnly    bool // no identity/bootstrap read-only problem
}

// Facts are what the manager knows of one built-in without reading the store.
type Facts = facts

// Hold is why the hub does not hand the built-in off by itself, "" when it may. No package goes in for one that is
// off, was uninstalled, cannot be verified or waits for a permission. One the owner never changed (not Saved) is
// treated as a saved one: it is running, so its package continues it. Its row is written when the package goes in.
// Until #44896 it waited for the owner ("zero silent installs"); what stays is that nothing is switched on, brought
// back or granted without asking.
func Hold(f Facts) string {
	switch {
	case !f.OptedIn:
		return Manual
	case !f.ModuleOn:
		return ModuleOff
	case !f.BootstrapOK, !f.NotReadOnly:
		return Blocked
	case !f.Saved && !f.Enabled:
		return Disabled // off, and never saved: off is what the owner sees
	case !f.Finalized:
		return NotSaved
	case !f.NotSuperseded:
		return Blocked
	case !f.Enabled:
		return Disabled
	case !f.NoPendingGrant:
		return NeedsPermission
	}
	return ""
}

// HoldOrphan is why the hub does not let the official package take over the row of a built-in this build does not
// have, "" when it may. conflict: the built-in is in this build after all, so its own code may still serve the row, or
// the store could not be read. retained is HoldUnsaved's.
func HoldOrphan(enabled, conflict, retained bool) string {
	if !enabled {
		return Disabled
	}
	return HoldUnsaved(conflict, retained)
}

// HoldUnsaved is what still holds a built-in without a row that Hold lets go, once the store was read. conflict: the
// store has a row of it after all, or could not be read. retained: an uninstalled installation left its settings in
// the slot. Continuing would pick them up unasked, so only the owner's confirmation settles it.
func HoldUnsaved(conflict, retained bool) string {
	switch {
	case conflict:
		return Blocked
	case retained:
		return NotSaved
	}
	return ""
}
