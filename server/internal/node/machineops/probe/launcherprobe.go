package probe

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretref"
)

// What a ~/.zshrc launcher really sets, for its page in Settings › Models: reading the function's text misses everything a
// helper (`_claude_proxy URL TOKEN MODEL WINDOW`) or a local variable does, so the node runs the launcher in a
// subshell with the agents stubbed out (LauncherProbeScript).

// Probe is what a launcher would run: the agent, its arguments, the environment it sets. File: the launcher is a file
// on PATH, which the probe did not run (the stubs cannot reach into it): it is read instead (pathlaunchers.go).
type Probe struct {
	Agent      string
	Args       []string
	Env        map[string]string
	File       string
	FileFP     string
	Program    string
	HelperPath string
	// Shell is the shell's environment before the launcher ran (what ~/.zshrc exports for everything); nil when it
	// was not seen (a wrapper script read from its text).
	Shell map[string]string
	// Unset are the variables of Shell the agent did not get (`env -u NAME`, `unset NAME` in the launcher), sorted.
	Unset []string
	// EnvUnknown is set by the static wrapper probe when it cannot reconstruct the effective environment.
	EnvUnknown bool
	// called is what a launcher's function passed the file of its own name (File): Args, Env and Unset; nil when the
	// shell itself found the file for the name.
	called *Probe
	// KeyHelper is the apiKeyHelper of the --settings a claude launcher passes (a command that prints the key, which
	// Claude Code runs itself, #29714): what a quota read runs when the environment has no key. Never shown.
	KeyHelper string
}

// ParseProbe reads the report of a shell probe; ok says the launcher named an agent.
func ParseProbe(out string) (Probe, bool) {
	agent, file, args, env, shell, unset, called := ParseLauncherProbe(out)
	p := Probe{Agent: agent, File: file, Args: args, Env: env, Shell: shell, Unset: unset}
	if called { // a function forwarded to the file: kept apart from what reading the file says
		p.called = &Probe{Args: args, Env: env, Unset: unset}
		p.Args, p.Env, p.Unset = nil, map[string]string{}, nil
	}
	return p, agent != ""
}

// ReadScript reads a wrapper script's static probe for a path, with args in place of the script's own. It belongs to
// the node root, which owns wrapper parsing; it is injected so this package stays free of the node package.
type ReadScript func(path, home string, args []string) (Probe, error)

// ReadProbeFile reads the file a probe reported instead of running, with args in place of the script's own; when the
// launcher's function forwarded to it, with what the function passed, the script's values over what the script leaves of
// the function's environment.
func ReadProbeFile(p Probe, home string, args []string, readScript ReadScript, readHead func(string) (string, error)) (Probe, error) {
	if p.called != nil {
		args = p.called.Args
	}
	sp, err := readScript(p.File, home, args)
	if err != nil || p.called == nil {
		return sp, err
	}
	over, unset, unsure := LauncherProbeOver(p.called.Env, sp.Env, p.Shell, p.called.Unset, readHead, p.File, sp.HelperPath)
	sp.Env, sp.Unset, sp.Shell, sp.EnvUnknown = over, unset, p.Shell, sp.EnvUnknown || unsure
	return sp, nil
}

// ReadSettings reads a launcher's settings file (the node root owns its parsing and cwd rules).
type ReadSettings func(arg, cwd, home string) (map[string]any, error)

// Prober is what the node supplies to run a launcher probe outside the cache lock. The cache owns
// all generation, freshness and fingerprint state; the node owns the shell/script machinery.
type Prober interface {
	ScriptFile(name string) string
	Fingerprint(path string) string
	Probe(ctx context.Context, name string) (detail proto.LauncherDetail, file, fileFP string, err error)
}

const probeCacheTTL = 10 * time.Minute

// LauncherCache keeps the latest probed launcher details, per-name generation and the
// bound wrapper-script fingerprint. Its lifetime is the process; it is owned here so the node
// root does not hold its lock or pass it functions.
type LauncherCache struct {
	mu    sync.Mutex
	epoch uint64
	gen   map[string]uint64
	at    map[string]time.Time
	got   map[string]proto.LauncherDetail
	file  map[string]string
	fp    map[string]string
}

// NewLauncherCache builds an empty cache.
func NewLauncherCache() *LauncherCache {
	return &LauncherCache{
		gen:  map[string]uint64{},
		at:   map[string]time.Time{},
		got:  map[string]proto.LauncherDetail{},
		file: map[string]string{},
		fp:   map[string]string{},
	}
}

// DefaultLauncherCache is the process-wide cache: every connection of the node shares it.
var DefaultLauncherCache = NewLauncherCache()

// BumpEpoch invalidates every in-flight generation after local discovery changed.
func (c *LauncherCache) BumpEpoch() {
	c.mu.Lock()
	c.epoch++
	c.mu.Unlock()
}

// FreshDetail returns a cached detail whose timestamp is within the TTL.
func (c *LauncherCache) FreshDetail(name string, ttl time.Duration) (proto.LauncherDetail, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.at[name]
	if !ok || time.Since(at) >= ttl {
		return proto.LauncherDetail{}, false
	}
	return c.got[name], true
}

// CachedDetail returns the cached detail regardless of age.
func (c *LauncherCache) CachedDetail(name string) (proto.LauncherDetail, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.got[name]
	return d, ok
}

// EvictMany drops the named entries in one critical section and advances each generation so a
// late commit is stale.
func (c *LauncherCache) EvictMany(names []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range names {
		c.evictLocked(name)
	}
}

func (c *LauncherCache) evictLocked(name string) {
	delete(c.at, name)
	delete(c.got, name)
	delete(c.file, name)
	delete(c.fp, name)
	if c.gen == nil {
		c.gen = map[string]uint64{}
	}
	c.gen[name]++
}

// Lookup probes at most every 10 minutes per launcher: running one may run what it runs first (a script that
// fetches a token), so opening its page again should not repeat that. The probe runs outside the lock, and only a result
// whose generation and script fingerprint still match is kept; a failed one drops the entry. The
// error is the caller's or the probe's failure as it came (Error words it), so a start can tell one that ran out of time.
func (c *LauncherCache) Lookup(ctx context.Context, name string, p Prober) (proto.LauncherDetail, error) {
	curFile := p.ScriptFile(name)
	startFP := ""
	if curFile != "" {
		startFP = p.Fingerprint(curFile)
	}
	c.mu.Lock()
	startEpoch, startGen, hasAt, age, cached, cachedFile, cachedFP := c.stateLocked(name)
	c.mu.Unlock()
	if hasAt && age < probeCacheTTL {
		if cachedFile == "" && curFile == "" {
			return cached, nil
		}
		target := curFile
		if target == "" {
			target = cachedFile
		}
		if cachedFile != "" && target == cachedFile && cachedFP != "" && p.Fingerprint(target) == cachedFP {
			return cached, nil
		}
	}
	val, probeFile, probeFP, err := p.Probe(ctx, name)
	if err != nil {
		c.mu.Lock()
		curEpoch, curGen, _, _, _, _, _ := c.stateLocked(name)
		if curEpoch == startEpoch && curGen == startGen {
			c.evictLocked(name)
		}
		c.mu.Unlock()
		return val, err
	}
	curNow := p.ScriptFile(name)
	c.mu.Lock()
	curEpoch, curGen, _, _, _, _, _ := c.stateLocked(name)
	nowFP := ""
	if probeFile != "" {
		nowFP = p.Fingerprint(probeFile)
	}
	if boundFP, ok := canCommitProbeCache(startEpoch, curEpoch, startGen, curGen, curFile, startFP, probeFile, probeFP, curNow, nowFP); ok {
		c.commitLocked(name, val, probeFile, boundFP)
	}
	c.mu.Unlock()
	return val, nil
}

func (c *LauncherCache) stateLocked(name string) (epoch, gen uint64, hasAt bool, age time.Duration, detail proto.LauncherDetail, file, fp string) {
	at, ok := c.at[name]
	if ok {
		age = time.Since(at)
	}
	return c.epoch, c.gen[name], ok, age, c.got[name], c.file[name], c.fp[name]
}

func (c *LauncherCache) commitLocked(name string, detail proto.LauncherDetail, probeFile, boundFP string) {
	c.at[name] = time.Now()
	c.got[name] = detail
	if probeFile != "" {
		c.file[name], c.fp[name] = probeFile, boundFP
	} else {
		delete(c.file, name)
		delete(c.fp, name)
	}
	c.gen[name]++
}

// WithSettingsEnv puts the env of the --settings a claude launcher passes on top of what the probe saw. Claude Code
// reads that file itself once it runs, so a gateway and key set there (`alias work="claude --settings
// ~/.claude/settings.work.json"`) are not in the environment the stub printed, and the launcher looked like one with
// no gateway: no quota, no gateway on its page. Settings env wins over the process env, as in Claude Code. It also
// notes the file's apiKeyHelper (KeyHelper), the key's source when the environment has none. A file that cannot be
// read leaves the probe as it was. home: where ~ and a relative path are from.
func WithSettingsEnv(p Probe, home string, readSettings ReadSettings) Probe {
	if p.Agent != "claude" {
		return p
	}
	arg, _ := SettingsArgIndex(p.Args)
	if arg == "" {
		return p
	}
	s, err := readSettings(arg, home, home)
	if err != nil {
		return p
	}
	if helper, _ := s["apiKeyHelper"].(string); strings.TrimSpace(helper) != "" {
		p.KeyHelper = strings.TrimSpace(helper)
	}
	env, _ := s["env"].(map[string]any)
	if len(env) == 0 {
		return p
	}
	merged := make(map[string]string, len(p.Env)+len(env))
	maps.Copy(merged, p.Env)
	for k, v := range env {
		switch v := v.(type) {
		case string:
			merged[k] = v
		case float64:
			merged[k] = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			merged[k] = strconv.FormatBool(v)
		}
	}
	p.Env = merged
	return p
}

// --- what the probe means ---

// secretEnv: variables whose values are never shown.
var secretEnv = lazyre.New(`(?i)(KEY|TOKEN|SECRET|PASSWORD|AUTH|COOKIE|CREDENTIAL)`)

// launcherEnvKeys: the variables that configure the agent (the rest of a shell's environment is noise).
var launcherEnvKeys = lazyre.New(`^(ANTHROPIC_|CLAUDE_|CLAUDE_CODE_|API_TIMEOUT_MS$|DISABLE_|MAX_THINKING_TOKENS$|MAX_MCP_OUTPUT_TOKENS$|BASH_|MCP_|OPENAI_|CODEX_|HTTPS?_PROXY$|https?_proxy$|NO_PROXY$|no_proxy$)`)

// shownArgs are a probe's arguments for the page: an inline --settings (JSON whose env can hold the key) as {…}, and
// anything else that is a key by its form masked (MaskLauncherValue).
func shownArgs(args []string) []string {
	if args == nil {
		return nil
	}
	out := make([]string, len(args))
	for i, a := range args {
		switch {
		case i > 0 && args[i-1] == "--settings" && strings.HasPrefix(strings.TrimSpace(a), "{"):
			out[i] = "{…}"
		case strings.HasPrefix(a, "--settings=") && strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(a, "--settings=")), "{"):
			out[i] = "--settings={…}"
		default:
			out[i] = secretref.MaskLauncherValue(a)
		}
	}
	return out
}

// LauncherDetail turns a probe into the page's fields: agent, gateway, how it authenticates, every model tier, the
// context window, effort, flags, and the other settings — secrets masked.
func LauncherDetail(p Probe) proto.LauncherDetail {
	d := proto.LauncherDetail{Agent: p.Agent, Args: shownArgs(p.Args)}
	get := func(k string) string { return p.Env[k] }
	d.BaseURL = cmp.Or(get("ANTHROPIC_BASE_URL"), get("OPENAI_BASE_URL"))
	switch {
	case get("ANTHROPIC_AUTH_TOKEN") != "":
		d.Auth = "ANTHROPIC_AUTH_TOKEN"
	case get("ANTHROPIC_API_KEY") != "":
		d.Auth = "ANTHROPIC_API_KEY"
	case get("OPENAI_API_KEY") != "":
		d.Auth = "OPENAI_API_KEY"
	case get("CLAUDE_CODE_OAUTH_TOKEN") != "":
		d.Auth = "CLAUDE_CODE_OAUTH_TOKEN"
	case p.KeyHelper != "":
		d.Auth = "apiKeyHelper"
	}
	for _, m := range []struct{ label, key string }{
		{"主模型", "ANTHROPIC_MODEL"}, {"Fable", "ANTHROPIC_DEFAULT_FABLE_MODEL"}, {"Opus", "ANTHROPIC_DEFAULT_OPUS_MODEL"},
		{"Sonnet", "ANTHROPIC_DEFAULT_SONNET_MODEL"}, {"Haiku", "ANTHROPIC_DEFAULT_HAIKU_MODEL"},
		{"小模型", "ANTHROPIC_SMALL_FAST_MODEL"}, {"子 Agent", "CLAUDE_CODE_SUBAGENT_MODEL"},
	} {
		if v := get(m.key); v != "" {
			d.Models = append(d.Models, proto.LauncherModel{Role: m.label, Env: m.key, Model: v})
		}
	}
	if d.Agent != "claude" {
		if i := modelFlagIndex(p.Args); i >= 0 && i+1 < len(p.Args) {
			d.Models = append(d.Models, proto.LauncherModel{Role: "主模型", Env: "-m", Model: p.Args[i+1]})
		}
	}
	if w := cmp.Or(get("CLAUDE_CODE_MAX_CONTEXT_TOKENS"), get("CLAUDE_CODE_AUTO_COMPACT_WINDOW")); w != "" {
		d.ContextWindow, _ = strconv.Atoi(w)
	}
	if a := get("CLAUDE_CODE_AUTO_COMPACT_WINDOW"); a != "" && a != get("CLAUDE_CODE_MAX_CONTEXT_TOKENS") {
		d.CompactWindow, _ = strconv.Atoi(a)
	}
	d.Effort = get("CLAUDE_CODE_EFFORT_LEVEL")
	if t := get("API_TIMEOUT_MS"); t != "" {
		d.TimeoutMS, _ = strconv.Atoi(t)
	}
	shown := map[string]bool{"ANTHROPIC_BASE_URL": true, "OPENAI_BASE_URL": true, "CLAUDE_CODE_MAX_CONTEXT_TOKENS": true,
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW": true, "CLAUDE_CODE_EFFORT_LEVEL": true, "API_TIMEOUT_MS": true, d.Auth: true}
	for _, m := range d.Models {
		shown[m.Env] = true
	}
	var keys []string
	for k := range p.Env {
		if launcherEnvKeys.MatchString(k) && !shown[k] && p.Env[k] != "" { // set empty: cleared, nothing to show
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := p.Env[k]
		if secretEnv.MatchString(k) && v != "" {
			v = "•••"
		}
		if k == "ANTHROPIC_CUSTOM_HEADERS" {
			v = maskHeaderValues(v)
		}
		v = secretref.MaskLauncherValue(v) // a key in a header (ANTHROPIC_CUSTOM_HEADERS), a proxy's password
		d.Env = append(d.Env, proto.LauncherEnv{Key: k, Value: v})
	}
	return d
}

// modelFlagIndex returns the first index of `-m` or `--model`, -1 when absent.
func modelFlagIndex(args []string) int {
	i := slices.Index(args, "-m")
	if j := slices.Index(args, "--model"); j >= 0 && (i < 0 || j < i) {
		return j
	}
	return i
}

// maskHeaderValues keeps configured header names useful for diagnostics while treating every value as secret, not only
// values whose names happen to contain key, token or auth.
func maskHeaderValues(raw string) string {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		name, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(value) == "" {
			continue
		}
		lines[i] = strings.TrimSpace(name) + ": •••"
	}
	return strings.Join(lines, "\n")
}

// Script builds the probe harness command for launcher name with its arguments quoted.
func Script(name string, args ...string) string {
	if runtime.GOOS == "windows" {
		return hostproc.PowerShellProbeScript(name, args)
	}
	command := name
	for _, arg := range args {
		command += " " + osproc.ShellQuote(arg)
	}
	return LauncherProbeScript(name, command)
}

// ShellOutput runs a login-shell script and returns its output. The node root supplies the runner so this package
// stays free of its process setup.
type ShellOutput func(ctx context.Context, script string) (string, error)

var shellEnvProbeTimeout = 15 * time.Second

// ShellEnvProbe reads what a managed launcher inherits before personad launch applies its own settings.
func ShellEnvProbe(ctx context.Context, run ShellOutput) (Probe, error) {
	ctx, cancel := context.WithTimeout(ctx, shellEnvProbeTimeout)
	defer cancel()
	script := LauncherProbeEnv + "\n" + LauncherProbeShellEnv
	if runtime.GOOS == "windows" {
		script = hostproc.PowerShellProbeEnvironment
	}
	out, err := run(ctx, script)
	if err != nil {
		return Probe{}, errors.Join(ctx.Err(), err)
	}
	p, _ := ParseProbe(out)
	if p.Shell == nil {
		return Probe{}, usagequota.ErrProbeUnseen
	}
	return p, nil
}
