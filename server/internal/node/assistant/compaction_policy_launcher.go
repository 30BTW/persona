// Wave 12-2 Node-coupled compaction policy: the launcher declaration walk and
// the main-window eligibility decision. The root adapter supplies the Node
// state and the root-owned launcher env/settings helpers through the
// CompactionDeps port; no node root type crosses this boundary.
package assistant

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	toolSearchEnvName    = "ENABLE_TOOL_SEARCH"
	loopbackNoProxyBase  = "127.0.0.1,localhost"
	compactPolicyTimeout = 10 * time.Second
)

// CompactionRequest is the execution identity the policy reads. It has no
// exported fields; the node adapter constructs it from modelExecution.
type CompactionRequest struct {
	origin, configDir, model string
	originKnown              bool
	mainCompactWindow        int
}

// NewCompactionRequest builds a policy request projection.
func NewCompactionRequest(origin string, originKnown bool, configDir, model string, mainCompactWindow int) CompactionRequest {
	return CompactionRequest{
		origin: origin, originKnown: originKnown, configDir: configDir,
		model: model, mainCompactWindow: mainCompactWindow,
	}
}

func (r CompactionRequest) Origin() string         { return r.origin }
func (r CompactionRequest) OriginKnown() bool      { return r.originKnown }
func (r CompactionRequest) ConfigDir() string      { return r.configDir }
func (r CompactionRequest) Model() string          { return r.model }
func (r CompactionRequest) MainCompactWindow() int { return r.mainCompactWindow }

// CompactionResult is the policy the root assistantCompaction shell copies.
// It has no exported fields; accessors expose the computed values.
type CompactionResult struct {
	window, capacity               int
	pin                            bool
	ownSettings, profile, endpoint string
	endpointKnown, ownToolSearch   bool
	probe                          ProbeEnv
	probeAttached                  bool
	capEligible                    bool
}

// Window is the effective automatic-compact window before the manager cap.
func (r CompactionResult) Window() int { return r.window }

// Capacity is the declared context window.
func (r CompactionResult) Capacity() int { return r.capacity }

// Pin reports a managed launcher's Persona-owned environment.
func (r CompactionResult) Pin() bool { return r.pin }

// OwnSettings is the launcher's own --settings argument.
func (r CompactionResult) OwnSettings() string { return r.ownSettings }

// Profile is the resolved Claude config directory.
func (r CompactionResult) Profile() string { return r.profile }

// Endpoint is the resolved Anthropic base URL.
func (r CompactionResult) Endpoint() string { return r.endpoint }

// EndpointKnown reports whether the endpoint layers could tell.
func (r CompactionResult) EndpointKnown() bool { return r.endpointKnown }

// OwnToolSearch reports whether the launcher sets the tool-search variable.
func (r CompactionResult) OwnToolSearch() bool { return r.ownToolSearch }

// ProbeAttached reports that a kept launcher probe was read.
func (r CompactionResult) ProbeAttached() bool { return r.probeAttached }

// Probe is the kept probe projection.
func (r CompactionResult) Probe() ProbeEnv { return r.probe }

// CapEligible reports whether the manager main-compact window may apply.
func (r CompactionResult) CapEligible() bool { return r.capEligible }

// CompactionDeps is the Node state and root-owned helper surface the policy
// walk reads. The node root implements it in its wave forward file.
type CompactionDeps interface {
	Home() string
	AssistantAgent(ctx context.Context, launcher string) (string, error)
	ClaudeConfigPath(dir string) string
	ClaudeStartDir() (string, bool)
	ManagedLauncher(launcher string) (proto.ManagedLauncher, bool)
	LauncherEnvVars(env string) [][2]string
	ProviderEnv(l proto.ManagedLauncher, model, effort string, mainConversation bool) map[string]string
	SettingsArg(args []string) string
	ManagedBaseURL(l proto.ManagedLauncher) string
	KeptProbe(ctx context.Context, launcher string) (ProbeEnv, bool)
	CodexHome() string
	CompactionEnvReader() SettingsEnvReader
	StringEnvReader() SettingsEnvReader
	ManagedEnvLayers() ManagedEnvLayers
}

// CompactionPolicy computes what a launcher declares about compaction for a
// conversation in cwd, with the manager window handled by the root shell.
func CompactionPolicy(d CompactionDeps, launcher, cwd, settings string, execution CompactionRequest) CompactionResult {
	var c CompactionResult
	declare := func(window, capacity int) {
		c.window, c.capacity = SmallerCapacity(c.window, window), SmallerCapacity(c.capacity, capacity)
	}
	ctx, cancel := context.WithTimeout(context.Background(), compactPolicyTimeout)
	defer cancel()
	agent, agentErr := d.AssistantAgent(ctx, launcher)
	isCodex := agentErr == nil && agent == "codex"
	configDir, codexHome := os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("CODEX_HOME")
	if execution.ConfigDir() != "" {
		configDir = d.ClaudeConfigPath(execution.ConfigDir())
	} else if dir, ok := d.ClaudeStartDir(); ok && dir != "" {
		configDir = proto.ExpandHome(dir, d.Home())
	}
	if l, managed := d.ManagedLauncher(launcher); managed {
		c.pin = true
		if isCodex {
			declare(l.CompactWindow, ProviderCapacity(l, execution.Model()))
			for _, kv := range d.LauncherEnvVars(l.Env) {
				if kv[0] == "CODEX_HOME" {
					codexHome = kv[1]
				}
			}
		} else {
			// What the launch itself would set (CompactWindow, else the model's window; its env last), and its settings.
			env := d.ProviderEnv(l, execution.Model(), "", true)
			declare(ContextLimit(env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]), ProviderCapacity(l, execution.Model()))
			c.ownSettings = d.SettingsArg(l.Args)
			declare(SettingsCompaction(c.ownSettings, cwd, d.Home(), d.CompactionEnvReader()))
			// Its gateway is pinned in the start's settings (mergeManagedSettings): no other layer moves it. A local
			// launcher's program chooses its own, known only when its owner wrote it in the environment.
			c.endpoint = d.ManagedBaseURL(l)
			c.endpointKnown = !l.Local || c.endpoint != ""
			for _, kv := range d.LauncherEnvVars(l.Env) {
				c.ownToolSearch = c.ownToolSearch || kv[0] == toolSearchEnvName
			}
		}
	} else {
		p, probeOK := d.KeptProbe(ctx, launcher)
		if probeOK { // the probe the message's checks just read (#9097)
			declare(ContextLimit(p.Env()["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]), ContextLimit(p.Env()["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]))
			declare(0, compaction.CodexCapacity(p.Args()))
			c.ownSettings = d.SettingsArg(p.Args())
			declare(SettingsCompaction(c.ownSettings, cwd, d.Home(), d.CompactionEnvReader()))
			if dir := p.Env()["CLAUDE_CONFIG_DIR"]; dir != "" && execution.ConfigDir() == "" {
				configDir = dir
			}
			if dir := p.Env()["CODEX_HOME"]; dir != "" {
				codexHome = dir
			}
		}
		if !isCodex {
			declare(ContextLimit(os.Getenv("CLAUDE_CODE_AUTO_COMPACT_WINDOW")), ContextLimit(os.Getenv("CLAUDE_CODE_MAX_CONTEXT_TOKENS")))
			if configDir == "" {
				configDir = filepath.Join(d.Home(), ".claude")
			}
			declare(SettingsCompaction(filepath.Join(configDir, "settings.json"), cwd, d.Home(), d.CompactionEnvReader()))
			for _, file := range []string{"settings.json", "settings.local.json"} {
				declare(SettingsCompaction(filepath.Join(cwd, ".claude", file), cwd, d.Home(), d.CompactionEnvReader()))
			}
			if probeOK {
				c.probe = p
				c.probeAttached = true
				c.endpoint, c.ownToolSearch = ClaudeEndpoint(p, c.ownSettings, configDir, cwd, d.Home(),
					toolSearchEnvName, d.StringEnvReader(), d.ManagedEnvLayers())
				c.endpointKnown = true
			}
		}
	}
	c.profile = configDir
	if isCodex {
		if codexHome == "" {
			codexHome = d.CodexHome()
		}
		if b, err := os.ReadFile(filepath.Join(codexHome, "config.toml")); err == nil {
			declare(0, compaction.CodexCapacity([]string{string(b)}))
		}
	}
	declare(SettingsCompaction(settings, cwd, d.Home(), d.CompactionEnvReader()))
	if c.window > 0 && c.capacity > 0 && c.capacity < c.window {
		c.window = c.capacity // no compaction window past the context window
	}
	c.capEligible = CanCapMainCompactWindow(c.pin, launcher, agent, agentErr)
	return c
}

// MainWindowOn is the window the manager sent with a conversation's start on
// launcher when that launcher applies it; elsewhere it is 0.
func MainWindowOn(d CompactionDeps, launcher string, window int) int {
	if window <= 0 {
		return 0
	}
	if _, managed := d.ManagedLauncher(launcher); managed {
		return window
	}
	if proto.IsExternalLauncher(launcher) {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), compactPolicyTimeout)
	defer cancel()
	agent, err := d.AssistantAgent(ctx, launcher)
	if CanCapMainCompactWindow(false, launcher, agent, err) {
		return window
	}
	return 0
}
