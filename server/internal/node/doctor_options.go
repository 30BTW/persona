package node

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// DefaultDoctorOptions is this machine's: the same places the node itself uses,
// without creating or moving any. The pure diagnostic core is
// machineops/doctor; this root builder binds the node-owned generators, probes
// and LaunchAgent machinery through narrow ports.
func DefaultDoctorOptions() (doctor.Options, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return doctor.Options{}, err
	}
	dir := identity.DataDir(home)
	// The node's own spelling of this program (selfprogram.go): the generated files name it, and another one would
	// read as stale here and --fix would write them back the other way. On split-binary installs where persona-node
	// serves the node while the user invokes `personad node doctor`, resolve the active node program so doctor checks
	// and fixes against persona-node rather than fighting it.
	_, bin, err := selfProgram(home, dir)
	if err != nil {
		return doctor.Options{}, err
	}
	nodeSock := nodeclient.SocketPath()
	bin = doctor.ResolveNodeProgram(context.Background(), nodeSock, home, dir, bin)
	opts := doctor.Options{
		Dir: dir, Bin: bin,
		NodeSock: nodeSock, RuntimeSock: RuntimeSocketPath(), HerdrSock: herdr.SocketPath(),
		ClaudeConfigDir: claudeDirOf(home), ClaudeVersion: claudeVersion, ClaudeProbe: claudeProbe,
		Orca:          doctorOrca,
		SessionRoutes: sessionRoutesCheckFromNode(nodeSock),
		CodexHooks:    codexHooksCheckFromNode(nodeSock, home),
		CodexHooksFix: codexHooksFixFor(home, dir, bin),
		ClaudePlugin:  doctorClaudePlugin,
	}
	if an := (&Node{home: home, dir: dir, bin: bin}); an.agyInstalled() {
		opts.AgyHooksFile = an.agyHooksFile()
	}
	withLaunchd(&opts, home)
	// Under the node's agent (a claude the node started runs the doctor) a reload would stop the doctor too: under
	// either label, today's or the one a Mac set up before the rename keeps.
	opts.InsideNode = isNodeLaunchdLabel(os.Getenv("XPC_SERVICE_NAME"))
	if runtime.GOOS != "windows" {
		opts.Preflight = preflightFromNode(opts.NodeSock, home, opts.ClaudeConfigDir)
	}
	if runtime.GOOS == "linux" {
		opts.MemoryProtection = doctor.CheckMemoryProtection
	}
	ensureDoctorPorts(&opts)
	return opts, nil
}

// ensureDoctorPorts fills any ports a caller or test left nil so a bare
// DoctorOptions runs against the node's real generator, sandbox and launchd wiring.
func ensureDoctorPorts(opts *doctor.Options) {
	if opts.GenerateFiles == nil {
		opts.GenerateFiles = func(bin, dir string, legacy bool) ([]doctor.GeneratedFile, error) {
			files, err := generatedFiles(bin, dir, legacy)
			out := make([]doctor.GeneratedFile, len(files))
			for i, f := range files {
				out[i] = doctor.GeneratedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}
			}
			return out, err
		}
	}
	if opts.AlternateMCP == nil {
		opts.AlternateMCP = func(bin, dir string) (doctor.GeneratedFile, error) {
			f, err := agentMCPGeneratedFile(bin, dir, false)
			return doctor.GeneratedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}, err
		}
	}
	if opts.WriteFiles == nil {
		opts.WriteFiles = func(dir string, files []doctor.GeneratedFile) error {
			root := make([]generatedFile, len(files))
			for i, f := range files {
				root[i] = generatedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}
			}
			return writeGeneratedFiles(dir, root)
		}
	}
	if opts.ExtensionOwner == nil {
		opts.ExtensionOwner = extensionHookOwner
	}
	if opts.SandboxOn == nil {
		opts.SandboxOn = agentSandboxOn
	}
	if opts.SandboxProbe == nil {
		opts.SandboxProbe = agentSandboxProbe
	}
	if opts.ReadSandboxStatus == nil {
		opts.ReadSandboxStatus = sandboxStatusPort
	}
	if opts.CheckAgyHooks == nil {
		opts.CheckAgyHooks = func(o doctor.Options) doctor.Check { return checkAgyHooks(o) }
	}
	if opts.FixAgyHooks == nil {
		opts.FixAgyHooks = fixAgyHooks
	}
	if opts.LaunchdDomain == nil {
		opts.LaunchdDomain = launchdDomain
	}
	if opts.LaunchAgentCheck == nil {
		opts.LaunchAgentCheck = func(ctx context.Context, o doctor.Options) doctor.Check {
			return checkLaunchAgent(inspectLaunchAgent(ctx, o), o)
		}
	}
	if opts.FixLaunchAgent == nil {
		opts.FixLaunchAgent = func(ctx context.Context, o doctor.Options) (bool, bool, string, error) {
			a := inspectLaunchAgent(ctx, o)
			wrote, reloaded, err := fixLaunchAgent(ctx, o, a)
			return wrote, reloaded, a.logPath, err
		}
	}
	if opts.WaitForRestart == nil {
		opts.WaitForRestart = func(ctx context.Context, o doctor.Options, before doctor.Report) []string {
			return waitForRestart(ctx, o, before)
		}
	}
}

// doctorOrca is what this machine has of Orca, for the doctor: node.info's row (orcaEngine).
func doctorOrca(ctx context.Context) proto.Engine { return orcaEngine(ctx, orcaClient()) }

func splitProgramsDisabled() bool              { return doctor.SplitProgramsDisabled() }
func execName(program string) string           { return doctor.ExecName(program) }
func isExecutableFileInfo(st os.FileInfo) bool { return doctor.IsExecutableFileInfo(st) }
func isDaemonProgram(bin string) bool          { return doctor.IsDaemonProgram(bin) }
func nodeProgramForDir(ctx context.Context, nodeSock, home, dir, selfBin string) string {
	return doctor.ResolveNodeProgram(ctx, nodeSock, home, dir, selfBin)
}

// withLaunchd configures the resident node and legacy Antigravity LaunchAgent checks on a Mac only.
func withLaunchd(o *DoctorOptions, home string) {
	if runtime.GOOS != "darwin" {
		return
	}
	o.LegacyAgyLaunchAgentsDir = filepath.Join(home, "Library", "LaunchAgents")
	// launchctl is asked only when both labels have a plist; bounded, as everything else here.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	withLaunchAgent(o, ctx, home, launchdDomain(), os.Getenv("XPC_SERVICE_NAME"), runLaunchctl)
}

// withLaunchAgent points the check at the agent pickNodeLaunchdLabel picks in domain, asking launchctl.
func withLaunchAgent(o *DoctorOptions, ctx context.Context, home, domain, self string,
	launchctl func(context.Context, ...string) (string, error)) {
	label := pickNodeLaunchdLabel(ctx, home, domain, self, launchctl)
	o.LaunchdTarget, o.Launchctl = domain+"/"+label, launchctl
	if isSMAppServiceNodeLabel(label) {
		o.LaunchAgent = label
		return
	}
	o.LaunchAgent = NodeLaunchAgentPath(home, label)
}
