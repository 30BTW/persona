package hub

import (
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
)

type serviceFinder = updateprogram.Finder

// systemServices builds the machine's default service finder.
func systemServices() serviceFinder { return updateprogram.SystemServices() }

func unitPrograms(file string, dropins []string, home string) []string {
	return updateprogram.UnitPrograms(file, dropins, home)
}

func homePath(p, home string) string { return updateprogram.HomePath(p, home) }

// readLaunchdJob reads a launchd property list (XML or binary plist via plutil) into the root's shared plistJob
// alias that setup_service.go and the local-node adapters read.
func readLaunchdJob(file string) (plistJob, bool) { return updateprogram.ReadLaunchdJob(file) }
