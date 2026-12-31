package node

import (
	"context"
	"path/filepath"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// Visible, reversible model recovery for the main and leader/supervisor conversations (#7824).
//
// The runtime's own refusal fallback is recorded by the runtime itself (ModelRefusal). When the runtime does not
// switch, the node's bounded recovery (assistant_recovery.go) restarts it on the next launcher model. That switch used
// to exist only in memory and was invisible to clients; the records here make it a Session field the apps render,
// persist it through session state so a node restart keeps it, and return the conversation to its configured model as
// soon as that model answers an availability probe again. Worker Agent conversations keep their own cheaper-tier
// behavior and carry no marker.

// recoveryProtected reports the main/leader conversation owner policy; the pure predicate is W122ProtectedState.
func (n *Node) recoveryProtected(id string) bool {
	if n.state == nil {
		return false
	}
	st, ok := n.state.Get(id)
	return nodeassistant.W122ProtectedState(ok, st.IsMain(), st.FollowsSetting())
}

// modelRecovery is what the apps are shown of conversation id's model recovery; treat it as immutable.
func (n *Node) modelRecovery(id string) *proto.ModelRecovery {
	return n.processes.MarkOf(markRecords{n}, id)
}

// releaseModelRecovery has conversation id go back to its configured model.
func (n *Node) releaseModelRecovery(id, configured string) {
	n.mu.Lock()
	had := n.processes.ReleaseMark(markRecords{n}, id, configured)
	n.mu.Unlock()
	if had {
		n.processes.RecordMark(markRecords{n}, id)
		n.notifySessions()
	}
}

// assistantModelProbe asks a launcher's gateway for one token, to say whether it serves the model and has quota right now.
// Tests replace it; only a 2xx (including a refusal answer) proves availability.
var assistantModelProbe = func(ctx context.Context, n *Node, launcher, model string) bool {
	base, key, headers := n.launcherGateway(ctx, launcher)
	if base == "" || key == "" || model == "" {
		return false
	}
	return nodeassistant.ProbeGateway(ctx, base, key, n.resolvedLauncherModel(ctx, launcher, model), headers)
}

// launcherGateway resolves base/key/headers with --settings env, user settings then process env; the key is never logged.
func (n *Node) launcherGateway(ctx context.Context, launcher string) (base, key, headers string) {
	p, err := n.launcherProbe(ctx, launcher)
	if err != nil {
		return "", "", ""
	}
	flag := map[string]string{}
	if arg := settingsArg(p.Args); arg != "" {
		if s, err := readLauncherSettings(arg, n.home, n.home); err == nil {
			flag = settingsEnv(s)
		}
	}
	dir := nodeassistant.LauncherGatewayConfigDir(p.Env, n.home)
	user := map[string]string{}
	if s, err := readLauncherSettings(filepath.Join(dir, "settings.json"), n.home, n.home); err == nil {
		user = settingsEnv(s)
	}
	return nodeassistant.W122GatewayEnv(p.Env, flag, user)
}

// settingsEnv delegates to assistantrecovery.SettingsEnv for root callers and tests.
func settingsEnv(s map[string]any) map[string]string { return assistantrecovery.SettingsEnv(s) }

// resolvedLauncherModel resolves an alias to its concrete gateway identity via W122ResolvedModel.
func (n *Node) resolvedLauncherModel(ctx context.Context, launcher, model string) string {
	list, err := assistantRecoveryModels(ctx, n, launcher)
	if err != nil {
		return model
	}
	return nodeassistant.W122ResolvedModel(list, model)
}

// markRecords is the node side of the recovery marks: the sessions' records, the gateways and the list.
type markRecords struct{ n *Node }

func (d markRecords) ModelSession(id string) nodeassistant.W122ModelSession {
	if d.n.state == nil {
		return nodeassistant.W122ModelSession{}
	}
	st, ok := d.n.state.Get(id)
	return nodeassistant.W122NewModelSession(ok, st.IsMain(), st.FollowsSetting(), st.Launcher(), st.ModelFromRecovery(), st.ModelRecovery())
}

func (d markRecords) ModelSessions() map[string]nodeassistant.W122ModelSession {
	sessions := d.n.state.ModelSessions()
	if sessions == nil {
		return nil
	}
	out := make(map[string]nodeassistant.W122ModelSession, len(sessions))
	for id, s := range sessions {
		out[id] = nodeassistant.W122NewModelSession(true, s.Main, s.FollowsSetting, s.Launcher, s.FromRecovery, s.Recovery)
	}
	return out
}

func (d markRecords) KeepMark(id string, r *proto.ModelRecovery) {
	d.n.state.SaveModelRecovery(id, r)
}

func (d markRecords) ModelAnswers(ctx context.Context, launcher, model string) bool {
	return assistantModelProbe(ctx, d.n, launcher, model)
}

func (d markRecords) MarksChanged() { d.n.notifySessions() }
