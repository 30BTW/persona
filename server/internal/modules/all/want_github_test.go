//go:build !persona_without_github && !persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func init() { wantModules = append(wantModules, "github") }

func TestGitHubStandardRegistration(t *testing.T) {
	count := 0
	for _, p := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if p.Module != "github" {
			continue
		}
		count++
		m, err := extension.Parse(p.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if m.ID != "github" || len(m.Connectors()) != 1 || p.Subcommand != m.ID || p.DisableBuiltinHandoff || !p.EnabledByDefault || p.Run == nil {
			t.Fatal("expected a handoff-capable GitHub program with the existing connector default")
		}
	}
	if count != 1 || !builtinext.ProgramOff(moduleswitch.Off("github"), "github") {
		t.Fatalf("GitHub programs: %d", count)
	}
}
