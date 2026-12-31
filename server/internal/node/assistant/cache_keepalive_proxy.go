package assistant

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/proto"
)

// Wave 12-2 effective proxy environment resolution for Claude assistant
// starts. The node root owns launcher state, settings files and the kept
// shell probe; those operations cross the ProxyEnvDeps port.

// ProbeView is the portable projection of the root launcher Probe the proxy
// resolution reads (environment, shell snapshot and unsets).
type ProbeView struct {
	env   map[string]string
	shell map[string]string
	unset []string
}

// NewProbeView builds a launcher probe projection.
func NewProbeView(env, shell map[string]string, unset []string) ProbeView {
	return ProbeView{env: env, shell: shell, unset: unset}
}

func (p ProbeView) Env() map[string]string   { return p.env }
func (p ProbeView) Shell() map[string]string { return p.shell }
func (p ProbeView) Unset() []string          { return p.unset }
func (p ProbeView) IsZero() bool             { return p.env == nil && p.shell == nil && len(p.unset) == 0 }

// Compaction is the portable projection of the root assistantCompaction fields
// proxy resolution reads.
type Compaction struct {
	profile       string
	endpoint      string
	endpointKnown bool
	ownSettings   string
	probe         *ProbeView
}

// NewCompaction builds the compaction projection.
func NewCompaction(profile, endpoint string, endpointKnown bool, ownSettings string, probe *ProbeView) Compaction {
	return Compaction{
		profile:       profile,
		endpoint:      endpoint,
		endpointKnown: endpointKnown,
		ownSettings:   ownSettings,
		probe:         probe,
	}
}

func (c Compaction) Profile() string     { return c.profile }
func (c Compaction) Endpoint() string    { return c.endpoint }
func (c Compaction) EndpointKnown() bool { return c.endpointKnown }
func (c Compaction) OwnSettings() string { return c.ownSettings }
func (c Compaction) Probe() *ProbeView   { return c.probe }

// ProxyEnvDeps lists exactly the node operations ClaudeEffectiveProxyEnv uses.
// The root adapter implements it; no root type crosses the boundary.
type ProxyEnvDeps interface {
	Home() string
	ManagedLauncher(launcher string) (proto.ManagedLauncher, bool)
	ProviderEnv(l proto.ManagedLauncher, a, b string, c bool) map[string]string
	DefaultClaudeDir() string
	KeptProbe(ctx context.Context, launcher string) (ProbeView, error)
	ManagedEnv(l proto.ManagedLauncher) []string
	EnvClearFor(l proto.ManagedLauncher) []string
	MergesNoProxy(l proto.ManagedLauncher) bool
	UserNoProxy(l proto.ManagedLauncher, profileDir string) map[string]string
	WithInheritedNoProxy(own []string, lookup func(string) string) []string
	EnvList(m map[string]string) []string
	WithoutEnv(list []string, clear []string) []string
	ReadSettingsEnvMap(arg, cwd, home string) map[string]string
	ManagedSettingsProxyLayer(l proto.ManagedLauncher, profileDir, endpoint string) map[string]string
	ClaudeManagedEnvLayers() []string
	ClaudeEnvLayers(probe ProbeView, ownSettings, profileDir, cwd, home string) (layers []map[string]string, shell map[string]string)
	// ProxyEnvKeys returns the root test-visible proxy key spellings.
	ProxyEnvKeys() []string
}

// ClaudeEffectiveProxyEnv resolves the effective proxy environment (both
// spellings of HTTP_PROXY, HTTPS_PROXY, ALL_PROXY and NO_PROXY) for a Claude
// assistant start, mirroring Claude Code's precedence (administrator policy >
// Persona settings > launcher/project/user settings > effective process
// environment) and managed-launcher dead-proxy stripping.
func ClaudeEffectiveProxyEnv(d ProxyEnvDeps, launcher, cwd, settings, configPath string, c Compaction) map[string]string {
	keys := d.ProxyEnvKeys()
	profileDir := cmp.Or(configPath, c.Profile())
	if l, managed := d.ManagedLauncher(launcher); managed {
		if profileDir == "" {
			if dir := d.ProviderEnv(l, "", "", false)["CLAUDE_CONFIG_DIR"]; dir != "" {
				profileDir = proto.ExpandHome(dir, d.Home())
			} else {
				profileDir = d.DefaultClaudeDir()
			}
		}
		// All managed launchers share the kept shell probe. The snapshot includes unsets from startup files.
		shell := EnvListToMap(os.Environ())
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		probe, err := d.KeptProbe(ctx, "")
		cancel()
		if err == nil {
			shell = probe.Shell()
		}
		own := d.ManagedEnv(l)
		clear := d.EnvClearFor(l)
		if d.MergesNoProxy(l) {
			userNP := d.UserNoProxy(l, profileDir)
			own = d.WithInheritedNoProxy(own, func(k string) string { return cmp.Or(userNP[k], shell[k]) })
		}
		procList := append(d.WithoutEnv(d.EnvList(ResolveProxyEnvFromLayers(nil, shell, keys)), clear), own...)
		procList = netdiag.WithoutDeadProxies(procList, own, c.Endpoint(), nil)
		base := EnvListToMap(procList)

		var layers []map[string]string
		for _, f := range d.ClaudeManagedEnvLayers() {
			layers = append(layers, d.ReadSettingsEnvMap(f, cwd, d.Home()))
		}
		if settings != "" {
			layers = append(layers, d.ReadSettingsEnvMap(settings, cwd, d.Home()))
		} else {
			layers = append(layers, d.ManagedSettingsProxyLayer(l, profileDir, c.Endpoint()))
		}
		layers = append(layers, d.ReadSettingsEnvMap(c.OwnSettings(), cwd, d.Home()))
		if cwd != "" {
			layers = append(layers,
				d.ReadSettingsEnvMap(filepath.Join(cwd, ".claude", "settings.local.json"), cwd, d.Home()),
				d.ReadSettingsEnvMap(filepath.Join(cwd, ".claude", "settings.json"), cwd, d.Home()),
			)
		}
		if profileDir != "" {
			layers = append(layers, d.ReadSettingsEnvMap(filepath.Join(profileDir, "settings.json"), cwd, d.Home()))
		}
		return ResolveProxyEnvFromLayers(layers, base, keys)
	}

	if profileDir == "" {
		profileDir = filepath.Join(d.Home(), ".claude")
	}
	var probe ProbeView
	if p := c.Probe(); p != nil {
		probe = *p
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		p, err := d.KeptProbe(ctx, launcher)
		cancel()
		if err == nil {
			probe = p
		}
	}
	layers, shell := d.ClaudeEnvLayers(probe, c.OwnSettings(), profileDir, cwd, d.Home())
	if cwd == "" {
		// claudeEnvLayers joins relative .claude/settings*.json when cwd is empty;
		// rebuild layers without project settings in that case.
		layers = nil
		for _, f := range d.ClaudeManagedEnvLayers() {
			layers = append(layers, d.ReadSettingsEnvMap(f, "", d.Home()))
		}
		layers = append(layers,
			d.ReadSettingsEnvMap(c.OwnSettings(), "", d.Home()),
			d.ReadSettingsEnvMap(filepath.Join(profileDir, "settings.json"), "", d.Home()),
			probe.Env(),
		)
	}
	if settings != "" {
		adminCount := len(d.ClaudeManagedEnvLayers())
		ours := d.ReadSettingsEnvMap(settings, cwd, d.Home())
		layers = append(append(append([]map[string]string{}, layers[:adminCount]...), ours), layers[adminCount:]...)
	}
	return ResolveProxyEnvFromLayers(layers, shell, keys)
}
