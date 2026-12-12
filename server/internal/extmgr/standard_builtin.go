package extmgr

import (
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func (h *Manager) addStandardBuiltins(reg *extension.Registry) {
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if err := h.addStandardBuiltin(reg, desc); err != nil {
			h.logf("standard extension %s: %v", desc.Subcommand(), err)
		}
	}
}

func (h *Manager) addStandardBuiltin(reg *extension.Registry, desc builtinext.StandardExtension) error {
	raw, locales := desc.Package()
	manifest, err := extension.Parse(raw)
	if err != nil {
		return err
	}
	if builtinext.ProgramOff(h.modules(), desc.Subcommand()) {
		reg.HoldModule(manifest.ID, true)
		return nil
	}
	if manifest.Runtime == nil || manifest.Runtime.IsDeno() || len(manifest.Runtime.Args) != 0 {
		return errors.New("standard built-ins require a process runtime with no command-line arguments")
	}
	translations := extension.Translations{}
	for _, lang := range i18n.Langs {
		if raw, exists := locales[string(lang)]; exists {
			translation, err := extension.ParseTranslation(raw)
			if err != nil {
				return fmt.Errorf("%s/%s.json: %w", extension.L10nDir, lang, err)
			}
			translations[lang] = translation
		}
	}
	manifest.Runtime.Command = extension.Command{Path: "personad"}
	manifest.Runtime.Args = []string{desc.Subcommand()}
	enabled, handoff := desc.Defaults()
	if err := reg.AddStandardBuiltin(manifest, enabled, translations); err != nil {
		return err
	}
	if handoff {
		reg.AllowBuiltinHandoff(manifest.ID)
	}
	return nil
}
