//go:build !persona_without_second_opinion && !persona_core_only

package all

func init() { wantModules = append(wantModules, "second-opinion") }
