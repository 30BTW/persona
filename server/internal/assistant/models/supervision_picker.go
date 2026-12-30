package models

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// supervisionPickerLaunchers keeps unsupported connections visible with a reason in the supervision picker;
// filtering never grants permission to execute or starts a provider to probe it.
func supervisionPickerLaunchers(list []assistantwire.ConfiguredLauncher, unavailable []UnavailableLauncher, lang i18n.Lang) ([]assistantwire.ConfiguredLauncher, []UnavailableLauncher) {
	inventory := make([]proto.Launcher, 0, len(list))
	for _, l := range list {
		inventory = append(inventory, l.Launcher)
	}
	args := supervisionNamesArgs(lang, proto.SupervisionLauncherNames(inventory))
	fits := []assistantwire.ConfiguredLauncher{}
	for _, l := range list {
		if proto.LauncherSupervisionPolicy(l.Launcher) {
			fits = append(fits, l)
			continue
		}
		unavailable = append(unavailable, UnavailableLauncher{Name: l.Name, DisplayName: l.DisplayName, Kind: "launcher", Agent: l.Agent, Code: assistantwire.CodeSupervisionRuntime, Reason: i18n.T(lang, "rpc-errors.assistant_supervision_runtime", args)})
	}
	return fits, unavailable
}

func supervisionNamesArgs(lang i18n.Lang, names []string) i18n.Args {
	label := strings.Join(names, ", ")
	if label == "" {
		label = i18n.T(lang, "rpc-errors.assistant_supervision_none")
	}
	return i18n.Args{"launchers": label}
}
