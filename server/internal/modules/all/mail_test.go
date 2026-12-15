package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/mailport"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// The mail module is provided to the extension manager exactly when the build tags keep it. Run with -tags
// persona_without_mail or persona_core_only as well (scripts/ci/server.sh).
func TestMailFollowsTheBuildTags(t *testing.T) {
	if got, want := mailport.Factory(moduleswitch.Set{}) != nil, slices.Contains(wantModules, "mail"); got != want {
		t.Fatalf("mail provided: %v, want %v for this build's tags", got, want)
	}
}

func TestMailStandardProgramFollowsBuildTags(t *testing.T) {
	want := slices.Contains(wantModules, "mail")
	count := 0
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.Module != "mail" {
			continue
		}
		count++
		m, err := extension.Parse(program.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if m.ID != "mail" || program.Subcommand != m.ID || len(m.Connectors()) != 1 || m.Connectors()[0].ID != m.ID || program.DisableBuiltinHandoff || !program.EnabledByDefault || program.Run == nil {
			t.Fatal("expected a handoff-capable Mail program")
		}
	}
	if count > 1 || (count == 1) != want || builtinext.ProgramOff(moduleswitch.Off("mail"), "mail") != want {
		t.Fatalf("Mail program count %d, compiled %v", count, want)
	}
	for _, module := range modules {
		info := module.Info()
		if info.ID == "mail" && (info.Feature != "module.mail" || info.HotReload || info.HostTarget == nil || info.HostTarget.Kind != "service" || info.HostTarget.ID != "mail") {
			t.Fatalf("changed Mail settings: %+v", info)
		}
	}
}
