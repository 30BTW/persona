//go:build !persona_without_web_publishing && !persona_core_only

package all

func init() { wantModules = append(wantModules, "web-publishing") }
