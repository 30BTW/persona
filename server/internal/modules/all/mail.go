//go:build !persona_without_mail && !persona_core_only

package all

import (
	standard "github.com/nwverse/persona/server/extensions/mail"
	"github.com/nwverse/persona/server/extensions/mail/program"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extmgr/mailport"
	"github.com/nwverse/persona/server/internal/modules/mail"
)

// Keep the original service settings target, feature and reload metadata.
func init() {
	module := mail.Module{}
	modules = append(modules, module)
	mailport.Provide(module.Info().ID, mail.Open)
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module: "mail", Subcommand: "mail", Summary: "Run the Mail connector",
		Manifest: standard.Manifest, Run: program.Run, EnabledByDefault: true,
	})
}
