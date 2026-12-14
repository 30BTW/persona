//go:build !persona_without_github && !persona_core_only

package all

import (
	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/extensions/github/program"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extmgr/githubport"
	"github.com/nwverse/persona/server/internal/modules/github"
)

// Keep the provider for the existing account settings and legacy hosts.
// Both installations run the public connector program.
func init() {
	modules = append(modules, github.Module{})
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module: "github", Subcommand: "github", Summary: "Run the GitHub connector",
		Manifest: gh.Manifest, Run: program.Run, EnabledByDefault: true,
	})
	githubport.Provide(github.Module{}.Info().ID, github.Provider)
}
