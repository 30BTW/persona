//go:build persona_core_only

package all

import "github.com/nwverse/persona/server/internal/extension"

func init() {
	extension.SetRetiredBuiltins(retiredBuiltins(), programInBuild)
}
