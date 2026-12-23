//go:build !persona_without_external_review && !persona_core_only

package all

func init() { wantModules = append(wantModules, "external-review") }
