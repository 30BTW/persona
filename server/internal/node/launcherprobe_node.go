package node

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// runLoginShellOutput runs a login-shell script and returns its output for the probe owner.
func runLoginShellOutput(ctx context.Context, script string) (string, error) {
	out, err := oneShot(loginShell(ctx, script)).Output()
	return string(out), err
}

var launcherProbeTimeout = 15 * time.Second

// nodeProber supplies the node-side probe machinery to the cache owner.
type nodeProber struct {
	n *Node
	mprobe.ScriptFileProber
}

func (p nodeProber) Fingerprint(path string) string { return scriptProbeFingerprint(path, p.n.home) }
func (p nodeProber) Probe(ctx context.Context, name string) (proto.LauncherDetail, string, string, error) {
	d, err := p.n.keptProbe(ctx, name)
	if err != nil {
		detail := proto.LauncherDetail{Error: err.Error()}
		if errors.Is(err, usagequota.ErrProbeUnseen) {
			detail.Agent = p.n.agentKindOf(name, "") // discovery only; starts must check Error
		}
		return detail, "", "", err
	}
	return mprobe.LauncherDetail(d), d.File, d.FileFP, nil
}

// launcherProbeCached probes at most every 10 minutes per launcher: running one may run what it runs first (a script that
// fetches a token), so opening its page again should not repeat that. Past that it reads the kept probe (keptProbe). The
// error is the caller's or the probe's failure as it came (Error words it), so a start can tell one that ran out of time.
func (n *Node) launcherProbeCached(ctx context.Context, name string) (proto.LauncherDetail, error) {
	if err := ctx.Err(); err != nil {
		return proto.LauncherDetail{Error: err.Error()}, err
	}
	if proto.IsExternalLauncher(name) {
		return proto.LauncherDetail{Agent: "claude", Error: nodeassistant.ExternalRefusal(ctx, "adapter_probe_unsupported").Error()}, nil
	}
	return mprobe.DefaultLauncherCache.Lookup(ctx, name, nodeProber{n: n})
}

// launcherProbe runs the probe on this machine (a login shell, so ~/.zshrc defines the launcher).
func (n *Node) launcherProbe(ctx context.Context, name string, args ...string) (mprobe.Probe, error) {
	if proto.IsExternalLauncher(name) {
		return mprobe.Probe{}, nodeassistant.ExternalRefusal(ctx, "adapter_probe_unsupported")
	}
	if !shellcmd.NameRe.MatchString(name) {
		return mprobe.Probe{}, fmt.Errorf("invalid launcher %q", name)
	}
	if n.isAgyRemoteCLI(name, true) { // reads the list first on a cold node: a probe's answer is kept for minutes
		name = agyAgent // the built-in remote row is agy itself, no command a probe could find (agyPaneLauncherQ)
	}
	listed := n.managed.Known() // before the probe: a list that arrives during it does not explain what the probe missed
	if path := n.scriptLauncher(ctx, name); path != "" {
		// A wrapper script on PATH is read, not run: the stubs below would not reach into it (pathlaunchers.go).
		p, err := scriptProbeIn(path, n.home, args)
		if err != nil {
			return mprobe.Probe{}, err
		}
		return mprobe.WithSettingsEnv(p, n.home, readLauncherSettings), nil
	}
	ctx, cancel := context.WithTimeout(ctx, launcherProbeTimeout)
	defer cancel()
	out, err := oneShot(loginShell(ctx, mprobe.Script(name, args...))).Output()
	if err != nil {
		return mprobe.Probe{}, errors.Join(ctx.Err(), err)
	}
	p, ok := mprobe.ParseProbe(string(out))
	if p.File != "" { // a file on PATH the list does not have as a wrapper script (yet): read, never run
		sp, err := mprobe.ReadProbeFile(p, n.home, args, scriptProbeIn, scriptHead)
		if err != nil {
			return p, err
		}
		return mprobe.WithSettingsEnv(sp, n.home, readLauncherSettings), nil
	}
	if !ok && !listed {
		return mprobe.Probe{}, nodekit.NotReady(usagequota.ErrProbeUnseen) // it may be a launcher added in Persona, not one of the shell's
	}
	if !ok {
		return mprobe.Probe{}, usagequota.ErrProbeUnseen
	}
	return mprobe.WithSettingsEnv(p, n.home, readLauncherSettings), nil
}

// settingsArg is the last --settings in args, "" for none: Claude Code keeps only the last one.
func settingsArg(args []string) string {
	arg, _ := mprobe.SettingsArgIndex(args)
	return arg
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func indexOf(list []string, want ...string) int {
	for i, s := range list {
		for _, w := range want {
			if s == w {
				return i
			}
		}
	}
	return -1
}

// killGroupOnCancel is osproc.KillGroupOnCancel; on Windows the child gets no console window either.
func killGroupOnCancel(cmd *exec.Cmd) {
	osproc.KillGroupOnCancel(cmd)
	prepareDesktopChild(cmd)
}

// oneShot runs a read-only command and leaves nothing it started running (osproc.OneShot, #42682). A launcher that runs
// a model stays on killGroupOnCancel: it may have started a proxy other sessions share.
func oneShot(cmd *exec.Cmd) osproc.OneShot {
	run := osproc.NewOneShot(cmd)
	prepareDesktopChild(cmd)
	return run
}
