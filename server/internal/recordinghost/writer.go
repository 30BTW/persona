package recordinghost

import (
	"context"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Withheld says why the recording program may not run now: recording is off, or
// what would run is not a package that may write recordings. The package in the
// slot is what counts, also on a build with the built-in program: a program
// that ran would be given the private bridges' tokens.
func (s *Service) Withheld(id string) error {
	if !s.serves(id) {
		return nil
	}
	if !s.deps.Writer.ModuleOn() {
		return i18n.Err("extension-identity.recording_off")
	}
	if !s.deps.Writer.Enabled() || !s.slotEmpty(id) && !s.mayWrite(id) {
		return i18n.Err("extension-identity.recording_not_supplied")
	}
	return nil
}

// slotEmpty: no package is loaded, as while the built-in is being registered.
// It never lets a program start: bindStartCheck asks for a package.
func (s *Service) slotEmpty(id string) bool {
	instance := s.instance(id)
	return instance == nil || instance.Package() == nil
}

// bindStartCheck asks again right before every start of the program, also one
// its supervisor makes after a crash, and before any credential is made for it:
// the package in the slot may write now, and is still the one spec was made of.
// The second question comes last, so both are about the same package. It runs
// while the manager may be waiting for this program to stop, and takes none of
// the locks held then (extensions.lockRuntime).
func (s *Service) bindStartCheck(id string, spec *host.Spec) {
	check, moved := spec.Check, spec.Moved
	spec.Check = func(ctx context.Context) error {
		if check != nil {
			if err := check(ctx); err != nil {
				return err
			}
		}
		if !s.mayWrite(id) {
			return i18n.Err("extension-identity.recording_not_supplied")
		}
		if moved != nil && moved() {
			return extension.ErrSettingsMoved
		}
		return nil
	}
}

// PackageChanged tells the runtime whether the complete official package holds
// the recording slot, switched on.
func (s *Service) PackageChanged(id string) {
	instance := s.instance(id)
	if !s.serves(id) || instance == nil {
		return
	}
	p := instance.Package()
	s.deps.Writer.SetPackaged(p != nil && PackageContract(id).Complete(p.Full) && instance.SuppliesModule())
}
