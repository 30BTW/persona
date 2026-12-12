package builtinext

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

type StandardExtension struct {
	command   string
	program   program
	manifest  []byte
	locales   map[string][]byte
	enabled   bool
	noHandoff bool
}

func (desc StandardExtension) WithProgram(command, summary string, run Program) StandardExtension {
	desc.command, desc.program.summary, desc.program.run = command, summary, run
	return desc
}

func (desc StandardExtension) WithModule(id string) StandardExtension {
	desc.program.module = id
	return desc
}

func (desc StandardExtension) WithPackage(manifest []byte, locales map[string][]byte) StandardExtension {
	desc.manifest, desc.locales = manifest, locales
	return desc
}

func (desc StandardExtension) EnabledByDefault() StandardExtension {
	desc.enabled = true
	return desc
}

func (desc StandardExtension) AllowBuiltinHandoff(allow bool) StandardExtension {
	desc.noHandoff = !allow
	return desc
}

func (desc StandardExtension) Subcommand() string { return desc.command }
func (desc StandardExtension) Package() ([]byte, map[string][]byte) {
	return desc.manifest, desc.locales
}
func (desc StandardExtension) Defaults() (enabled, allowBuiltinHandoff bool) {
	return desc.enabled, !desc.noHandoff
}

var standards []StandardExtension

func RegisterStandard(desc StandardExtension) {
	name, entry := desc.command, desc.program
	if strings.TrimSpace(name) == "" || entry.run == nil {
		panic("builtinext: a standard extension needs a subcommand and runner")
	}
	AddProgram(entry.module, name, entry.summary, entry.run)
	standards = append(standards, desc)
	if entry.module != "" {
		moduleswitch.Provided("builtinext.RegisterStandard", entry.module, func(switches moduleswitch.Set) bool {
			return slices.ContainsFunc(StandardExtensions(switches), func(active StandardExtension) bool {
				return active.command == name
			})
		})
	}
}

func StandardExtensions(switches moduleswitch.Set) []StandardExtension {
	var active []StandardExtension
	for _, desc := range standards {
		if !ProgramOff(switches, desc.command) {
			active = append(active, desc)
		}
	}
	return active
}
