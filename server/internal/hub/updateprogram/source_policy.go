package updateprogram

// SourcePolicy is how an update differs between the kinds of release: a published one (stable or beta), a
// development build and a saved version. Its steps ask this instead of the release. The zero SourcePolicy is a published
// release's.
type SourcePolicy struct{ development, backup bool }

// PolicyFor is the policy of what s holds.
func PolicyFor(s Selection) SourcePolicy {
	development := s.release.Development
	return SourcePolicy{development: development != nil, backup: development != nil && development.BackupID != ""}
}

// helperOperation is the development helper's operation that makes the files on this computer, with its first and
// last step.
func (p SourcePolicy) helperOperation() (operation, first, last string) {
	if p.backup {
		return "prepare_backup", "verify_snapshot", "prepare_artifacts"
	}
	return "build", "fetch", "manifest"
}

// stagesNodes says whether the computers' packages are staged too. A development build has no address they could be
// fetched from later, so it stages them even when the hub does not update its computers.
func (p SourcePolicy) stagesNodes(updatesNodes bool) bool { return updatesNodes || p.development }

// recordsAttempt says whether adopting.json holds the attempt from before the programs are saved. It keeps other
// installs out, and is the evidence when going back succeeds but the restart does not.
func (p SourcePolicy) recordsAttempt() bool { return p.development }

// replacesWeb says whether the release's own Web takes the place of a local override.
func (p SourcePolicy) replacesWeb() bool { return p.development }

// checksBeforeWaiting says whether the first wait for idle starts with a check of this computer. Its files took long
// to make here, so the owner learns at once when they cannot be installed.
func (p SourcePolicy) checksBeforeWaiting() bool { return p.development }

// signsRelease says whether macOS signing may have to adapt the programs to the installed ones. Files made here are
// signed when they are made.
func (p SourcePolicy) signsRelease() bool { return !p.development }

// takesSnapshot says whether the data is saved before a switch that migrates nothing. A controlled switch makes its
// own backup.
func (p SourcePolicy) takesSnapshot() bool { return p.development }
