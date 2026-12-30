package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// resumeModel is the --model a Claude Code conversation resumed in cwd through launcher with no configured model
// starts with (settings: the --settings it gets); the pure precedence logic lives in nodeassistant.ResolveResumeModel.
func (n *Node) resumeModel(launcher, cwd, settings, configDir string) string {
	if _, managed := n.managed.Launcher(launcher); managed {
		return ""
	}
	model, _ := n.resumeModelOf(launcher, cwd, settings, configDir)
	return model
}

// resumeModelOf is resumeModel for a launcher that is not managed, and whether what it starts claude with could be
// seen.
func (n *Node) resumeModelOf(launcher, cwd, settings, configDir string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := n.keptProbe(ctx, launcher) // the probe the message's checks just read (#9097)
	if err != nil {
		return "", false
	}
	if settings == "" {
		settings = settingsArg(p.Args)
	}
	in := nodeassistant.NewResumeModelInput(
		p.Agent, p.Args, p.Env, p.Shell, p.Unset,
		cwd, n.home, settings, configDir,
		claudeManagedSettingsDirs, claudeManagedSettings,
	)
	return nodeassistant.ResolveResumeModel(in, func(path string) (map[string]any, error) {
		return readLauncherSettings(path, cwd, n.home)
	})
}
