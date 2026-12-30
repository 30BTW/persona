package orchestrator

import (
	"context"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// Sources are the results quota collection consumes from other node owners.
// The quota owner never reaches into their state; the node root binds each
// provider to the owner that currently holds it. Every provider returns a list,
// registry or liveness result; no collection step is delegated back.
type Sources struct {
	codexHomes        func() []string
	beginCodexScan    func() CodexScan
	codexHomeReadable func(home string) bool

	claudeDirs        func() []string
	claudeProcessDirs func() []string
	claudeConfigPath  func(dir string) string
	claudeStreamPlan  func(launcher, configDir string) ClaudeLocalPlan

	usageLaunchers   func(ctx context.Context) (launchers []proto.Launcher, scripts map[string]string)
	cachedLaunchers  func() []proto.Launcher
	profileLaunchers func() []proto.Launcher

	runtimeLaunchers  func() []proto.Launcher
	driverRegistry    func() *agentexec.Registry
	cursorActiveSince func(since time.Time) bool
	dirReadable       func(dir string) bool

	profileEnv       func(id string) (map[string]string, error)
	builtinAgyPath   func() string
	trackProfileCall func(ctx context.Context, id string) (context.Context, func())

	hostClosed func(token any) bool

	localAgyStatus func(ctx context.Context, origin AgyOrigin) (usagequota.AgyIdentity, bool)

	seedEnv  func() []string
	realPath func(path string) string
}

// NewSources constructs the result providers.
func NewSources(
	codexHomes func() []string,
	beginCodexScan func() CodexScan,
	codexHomeReadable func(home string) bool,
	claudeDirs func() []string,
	claudeProcessDirs func() []string,
	claudeConfigPath func(dir string) string,
	claudeStreamPlan func(launcher, configDir string) ClaudeLocalPlan,
	usageLaunchers func(ctx context.Context) ([]proto.Launcher, map[string]string),
	cachedLaunchers func() []proto.Launcher,
	profileLaunchers func() []proto.Launcher,
	runtimeLaunchers func() []proto.Launcher,
	driverRegistry func() *agentexec.Registry,
	cursorActiveSince func(since time.Time) bool,
	dirReadable func(dir string) bool,
	profileEnv func(id string) (map[string]string, error),
	builtinAgyPath func() string,
	trackProfileCall func(ctx context.Context, id string) (context.Context, func()),
	hostClosed func(token any) bool,
	localAgyStatus func(ctx context.Context, origin AgyOrigin) (usagequota.AgyIdentity, bool),
	seedEnv func() []string,
	realPath func(path string) string,
) Sources {
	return Sources{
		codexHomes: codexHomes, beginCodexScan: beginCodexScan, codexHomeReadable: codexHomeReadable,
		claudeDirs: claudeDirs, claudeProcessDirs: claudeProcessDirs, claudeConfigPath: claudeConfigPath,
		claudeStreamPlan: claudeStreamPlan, usageLaunchers: usageLaunchers, cachedLaunchers: cachedLaunchers,
		profileLaunchers: profileLaunchers, runtimeLaunchers: runtimeLaunchers, driverRegistry: driverRegistry,
		cursorActiveSince: cursorActiveSince, dirReadable: dirReadable, profileEnv: profileEnv,
		builtinAgyPath: builtinAgyPath, trackProfileCall: trackProfileCall, hostClosed: hostClosed,
		localAgyStatus: localAgyStatus, seedEnv: seedEnv, realPath: realPath,
	}
}

// Ports are the process and file effects quota's own probe drivers need. The
// node root binds the shell and process helpers; the probe algorithm lives in
// this package.
type Ports struct {
	interactiveShell  func() (string, error)
	loginShell        func(ctx context.Context, command string) *exec.Cmd
	scriptPath        func(path string) string
	commandInProfile  func(cmd, dir string, quote func(string) string) string
	powerShellQuote   func(s string) string
	localShellArgs    func(args []string) string
	writeTempFile     func(dir, name, text string) (string, error)
	killGroupOnCancel func(cmd *exec.Cmd)
	msysCmdLine       func(cmd *exec.Cmd)
	claudeSettings    func(dir string) []byte
	claudeCommand     ClaudeUsageCommand
	codexProxyEnv     func(ctx context.Context) []string
	startCodexApp     func(ctx context.Context, cli, home, tempDir string, env []string) (CodexAppSession, error)
	agyWrapperGemini  func(ctx context.Context, pid int) string
}

// NewPorts constructs the process/file effect ports.
func NewPorts(
	interactiveShell func() (string, error),
	loginShell func(ctx context.Context, command string) *exec.Cmd,
	scriptPath func(path string) string,
	commandInProfile func(cmd, dir string, quote func(string) string) string,
	powerShellQuote func(s string) string,
	localShellArgs func(args []string) string,
	writeTempFile func(dir, name, text string) (string, error),
	killGroupOnCancel func(cmd *exec.Cmd),
	msysCmdLine func(cmd *exec.Cmd),
	claudeSettings func(dir string) []byte,
	claudeCommand ClaudeUsageCommand,
	codexProxyEnv func(ctx context.Context) []string,
	startCodexApp func(ctx context.Context, cli, home, tempDir string, env []string) (CodexAppSession, error),
	agyWrapperGemini func(ctx context.Context, pid int) string,
) Ports {
	return Ports{
		interactiveShell: interactiveShell, loginShell: loginShell, scriptPath: scriptPath,
		commandInProfile: commandInProfile, powerShellQuote: powerShellQuote, localShellArgs: localShellArgs,
		writeTempFile: writeTempFile, killGroupOnCancel: killGroupOnCancel, msysCmdLine: msysCmdLine,
		claudeSettings: claudeSettings,
		claudeCommand:  claudeCommand, codexProxyEnv: codexProxyEnv, startCodexApp: startCodexApp,
		agyWrapperGemini: agyWrapperGemini,
	}
}

// CodexScan is one refresh round's shared rollout listing.
type CodexScan interface {
	Rollouts(home string) []CodexRolloutFile
}

// CodexRolloutFile is the path and mtime of one Codex rollout the Codex owner listed.
type CodexRolloutFile struct {
	path    string
	modTime time.Time
}

// NewCodexRolloutFile builds a rollout listing entry for the root Codex owner.
func NewCodexRolloutFile(path string, modTime time.Time) CodexRolloutFile {
	return CodexRolloutFile{path: path, modTime: modTime}
}

// AgyOrigin identifies the companion worker behind a runtime connection.
type AgyOrigin struct {
	companion int
	worker    int
}

// Companion returns the companion pid.
func (o AgyOrigin) Companion() int { return o.companion }

// Worker returns the worker pid.
func (o AgyOrigin) Worker() int { return o.worker }

// RuntimeReport is the runtime-connection facts a usage.windows event needs.
type RuntimeReport struct {
	runtime    string
	daemon     bool
	builtinAgy bool
	localAgy   bool
	companion  int
	workerPIDs map[string]int
}

// NewRuntimeReport builds the report from the root runtime connection facts.
func NewRuntimeReport(runtime string, daemon, builtinAgy, localAgy bool, companion int, workerPIDs map[string]int) RuntimeReport {
	return RuntimeReport{
		runtime: runtime, daemon: daemon, builtinAgy: builtinAgy, localAgy: localAgy,
		companion: companion, workerPIDs: workerPIDs,
	}
}
