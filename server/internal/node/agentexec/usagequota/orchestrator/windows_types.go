package orchestrator

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

type claudeProbeState struct {
	at              time.Time
	hasWindows      bool
	nextReset       time.Time
	noPrintFallback bool
}

type agyProbeState struct {
	next   time.Time
	failed bool
}

type agyLauncher struct {
	name       string
	path       string
	profileID  string
	profileEnv map[string]string
	// usageRoot is the folder of usage-only directories (usagedir.Folder in the node's data directory), "" for none.
	usageRoot string
	// gemini is the ~/.gemini this launcher's agy uses when it is known: a profile's, or the one a wrapper's agy
	// process was seen with in its last ACP probe. "" reads the quota where the launcher's agy would anyway.
	gemini string
}

func (l agyLauncher) sourceKey() string {
	if l.profileID != "" {
		return profile.Scope(l.profileID)
	}
	return proto.AgyLauncherUsageSource(l.name)
}

func agyWrapperStateKey(launcher agyLauncher) string {
	return launcher.name + "\x00" + launcher.path
}

type agyWorkingSession struct {
	host     any
	launcher string
}

type agyIdentity struct {
	origin AgyOrigin
	at     time.Time
	value  usagequota.AgyIdentity
}
