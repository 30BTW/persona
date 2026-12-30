package codexstart

import (
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"slices"
	"strings"
)

// CheckEffort reports whether effort is one the model's catalog levels
// supports. The caller resolves the model's levels (an unknown model means the
// catalog had no opinion).
func CheckEffort(levels []string, model, effort string) error {
	if !slices.Contains(levels, effort) {
		return fmt.Errorf("Codex model %q does not support effort %q (available: %s)", model, effort, strings.Join(levels, ", "))
	}
	return nil
}

// CheckCatalogEffort is CheckEffort for model in a server's catalog; a model it does not list is left to the server.
func CheckCatalogEffort(models map[string]agentexec.CodexModelEfforts, model, effort string) error {
	if m, ok := models[model]; ok {
		return CheckEffort(m.Levels, model, effort)
	}
	return nil
}
