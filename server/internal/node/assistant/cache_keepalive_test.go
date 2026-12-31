package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCacheWarmChecksEffectiveOpening(t *testing.T) {
	for field, changed := range map[string]record.OpeningInputs{
		"supervision_instructions": record.NewOpeningInputs("", "next", "", "", ""),
		"style_instructions":       record.NewOpeningInputs("", "", "", "next", ""),
		"system_prompt":            record.NewOpeningInputs("", "", "", "", "next"),
	} {
		t.Run(field, func(t *testing.T) {
			_, frozen := record.CaptureOpening(false, record.OpeningInputs{})
			_, revised := record.CaptureOpening(false, changed)
			state := recordtest.New(map[string]recordtest.Row{"first": {Opening: frozen}, "second": {Opening: revised}})
			first, _ := state.Get("first")
			second, _ := state.Get("second")
			_, current, err := modelswitch.DecodeAssistantModel(json.RawMessage(`{"`+field+`":"next"}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			var started modelswitch.Execution
			if !ResolveWarmOpening(&current, first, false, false, nil) || !modelswitch.SameCacheWarmExecution(current, started) {
				t.Fatal("a manager edit displaced a frozen opening")
			}
			// A new opening matters even if an older manager omits the field.
			var omitted modelswitch.Execution
			if !ResolveWarmOpening(&omitted, second, false, false, nil) || modelswitch.SameCacheWarmExecution(omitted, started) {
				t.Fatal("a real opening change was ignored")
			}
		})
	}
}

func TestCacheWarmLegacyRuntimeOpening(t *testing.T) {
	cwd := t.TempDir()
	state := recordtest.New(map[string]recordtest.Row{"legacy": {Cwd: cwd}})
	st, _ := state.Get("legacy")
	refs := func(string) (bool, string, string) { return false, "", "" }
	started := modelswitch.Execution{FixedInstructions: "runtime instructions"}
	for _, fixed := range []string{"runtime instructions", "changed"} {
		if err := WritePreparedInstructions(cwd, "other instructions", fixed); err != nil {
			t.Fatal(err)
		}
		var current modelswitch.Execution
		if !ResolveWarmOpening(&current, st, true, true, refs) || modelswitch.SameCacheWarmExecution(current, started) != (fixed == "runtime instructions") {
			t.Fatalf("wrong runtime opening for %q", fixed)
		}
	}
}

type fakeCacheSettingsPort struct {
	written int
}

func (p *fakeCacheSettingsPort) SettingsArgIndex(argv []string) (string, int) {
	for i := len(argv) - 1; i >= 0; i-- {
		if strings.HasPrefix(argv[i], "--settings=") {
			return strings.TrimPrefix(argv[i], "--settings="), i
		}
		if argv[i] == "--settings" && i+1 < len(argv) {
			return argv[i+1], i + 1
		}
	}
	return "", -1
}

func (p *fakeCacheSettingsPort) ReadSettings(arg string) (CacheSettingsDoc, error) {
	b, err := os.ReadFile(arg)
	if err != nil {
		return nil, err
	}
	return ParseCacheSettings(b)
}

func (p *fakeCacheSettingsPort) WriteModelSettings(dir, kind string, out []byte) (string, error) {
	p.written++
	settingsDir := filepath.Join(dir, "launcher-settings")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(settingsDir, fmt.Sprintf("%s-%d.json", kind, p.written))
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func (p *fakeCacheSettingsPort) AddNoProxy(ours string, lookup func(string) string) (string, string) {
	return modelswitch.AddNoProxy(ours, lookup)
}

func (p *fakeCacheSettingsPort) MergeNoProxy(a, b string) string {
	return modelswitch.MergeNoProxy(a, b)
}

func TestApplyCacheProxyNoProxyForManagedLaunch(t *testing.T) {
	nodeDir := t.TempDir()
	port := &fakeCacheSettingsPort{}
	write := func(t *testing.T, name string, env map[string]any) string {
		t.Helper()
		b, err := json.Marshal(map[string]any{"env": env})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(nodeDir, "launcher-settings")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	envVal := func(env []string, key string) string {
		for _, kv := range env {
			if k, v, ok := strings.Cut(kv, "="); ok && k == key {
				return v
			}
		}
		return ""
	}
	readEnv := func(t *testing.T, path string) map[string]any {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Env map[string]any `json:"env"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Env
	}

	providerClear := []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"}
	proxyClear := []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"}

	t.Run("own proxy with empty NO_PROXY adds loopback to process env and ignores shell wildcard", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-own.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost",
			"no_proxy":           "127.0.0.1,localhost",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"HTTP_PROXY=http://proxy.example:3128", "NO_PROXY=", "no_proxy="}
		clear := append(slices.Clone(providerClear), proxyClear...)
		gotArgv, gotEnv, err := ApplyCacheProxyNoProxy(port, argv, env, clear, nil, nodeDir, func(string) string { return "*" })
		if err != nil {
			t.Fatal(err)
		}
		if envVal(gotEnv, "NO_PROXY") != "127.0.0.1,localhost" || envVal(gotEnv, "no_proxy") != "127.0.0.1,localhost" {
			t.Fatalf("process env NO_PROXY=%q no_proxy=%q", envVal(gotEnv, "NO_PROXY"), envVal(gotEnv, "no_proxy"))
		}
		gotSettings, _ := port.SettingsArgIndex(gotArgv)
		if gotSettings != settingsPath {
			t.Fatalf("settings rewritten unexpectedly: %q", gotSettings)
		}
	})

	t.Run("following proxy preserves shell-only NO_PROXY in process env and settings", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-follow.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost,gw.example.com",
			"no_proxy":           "127.0.0.1,localhost,gw.example.com",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"NO_PROXY=gw.example.com,.zshrc.example", "no_proxy=gw.example.com,.zshrc.example"}
		clear := append(slices.Clone(providerClear), "NO_PROXY", "no_proxy")
		gotArgv, gotEnv, err := ApplyCacheProxyNoProxy(port, argv, env, clear, map[string]string{}, nodeDir, func(k string) string {
			if k == "NO_PROXY" {
				return ".zshrc.example"
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		want := "127.0.0.1,localhost,gw.example.com,.zshrc.example"
		if envVal(gotEnv, "NO_PROXY") != want || envVal(gotEnv, "no_proxy") != want {
			t.Fatalf("process env NO_PROXY=%q no_proxy=%q, want %q", envVal(gotEnv, "NO_PROXY"), envVal(gotEnv, "no_proxy"), want)
		}
		gotSettings, _ := port.SettingsArgIndex(gotArgv)
		uenv := readEnv(t, gotSettings)
		if uenv["NO_PROXY"] != want || uenv["no_proxy"] != want {
			t.Fatalf("updated settings NO_PROXY=%q no_proxy=%q, want %q", uenv["NO_PROXY"], uenv["no_proxy"], want)
		}
	})

	t.Run("inherit without own NoProxy does not overwrite user settings with shell wildcard", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-user.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost,.user.example",
			"no_proxy":           "127.0.0.1,localhost,.user.example",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"NO_PROXY=*"}
		gotArgv, _, err := ApplyCacheProxyNoProxy(port, argv, env, providerClear, nil, nodeDir, func(string) string { return "*" })
		if err != nil {
			t.Fatal(err)
		}
		gotSettings, _ := port.SettingsArgIndex(gotArgv)
		if gotSettings != settingsPath {
			t.Fatalf("user settings NO_PROXY overwritten by shell wildcard: %q", gotSettings)
		}
	})

	t.Run("non-loopback base URL leaves argv and env unchanged", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-remote.json", map[string]any{
			"ANTHROPIC_BASE_URL": "https://gateway.example/anthropic",
		})
		argv := []string{"claude", "--settings=" + settingsPath}
		env := []string{"HTTP_PROXY=http://proxy.example:3128"}
		gotArgv, gotEnv, err := ApplyCacheProxyNoProxy(port, argv, env, nil, nil, nodeDir, func(string) string { return ".corp.example" })
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(gotArgv, argv) || !slices.Equal(gotEnv, env) {
			t.Fatalf("non-loopback settings modified: argv=%v env=%v", gotArgv, gotEnv)
		}
	})
}

func TestCacheWarmProxyFuncAndEnvLayers(t *testing.T) {
	resolveURL := func(t *testing.T, env map[string]string, target string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := CacheWarmProxyFunc(env)(req)
		if err != nil {
			t.Fatalf("proxy func error for %s: %v", target, err)
		}
		if u == nil {
			return ""
		}
		return u.String()
	}

	if !IsLoopbackBaseURL("http://127.0.0.1:43210/abc") || !IsLoopbackBaseURL("http://localhost:8080") || !IsLoopbackBaseURL("http://[::1]:8080") {
		t.Fatal("expected plain-HTTP loopback URLs to be recognized")
	}
	if IsLoopbackBaseURL("https://127.0.0.1:43210") || IsLoopbackBaseURL("http://gateway.example") || IsLoopbackBaseURL("://bad") {
		t.Fatal("unexpected loopback match")
	}

	m := EnvListToMap([]string{"HTTP_PROXY=http://first:1", "INVALID", "HTTP_PROXY=http://second:2", "NO_PROXY=a,b"})
	if m["HTTP_PROXY"] != "http://second:2" || m["NO_PROXY"] != "a,b" || len(m) != 2 {
		t.Fatalf("EnvListToMap=%v", m)
	}

	resolved := ResolveProxyEnvFromLayers(
		[]map[string]string{nil, {"HTTPS_PROXY": ""}, {"HTTP_PROXY": "http://layer:8080"}},
		map[string]string{"HTTPS_PROXY": "http://base:8080", "ALL_PROXY": "socks5://base:1080"},
		ProxyEnvKeys(),
	)
	if resolved["HTTPS_PROXY"] != "" || resolved["HTTP_PROXY"] != "http://layer:8080" || resolved["ALL_PROXY"] != "socks5://base:1080" {
		t.Fatalf("ResolveProxyEnvFromLayers=%v", resolved)
	}

	// Lower-case spellings win over upper-case, ALL_PROXY acts as fallback, and NO_PROXY bypasses both.
	env := map[string]string{
		"HTTP_PROXY": "http://upper:8080",
		"http_proxy": "http://lower:8080",
		"ALL_PROXY":  "socks5://fallback:1080",
		"NO_PROXY":   "direct.example",
	}
	if got := resolveURL(t, env, "http://gateway.example/v1/messages"); got != "http://lower:8080" {
		t.Fatalf("lowercase http_proxy = %q, want http://lower:8080", got)
	}
	if got := resolveURL(t, env, "https://gateway.example/v1/messages"); got != "socks5://fallback:1080" {
		t.Fatalf("ALL_PROXY fallback = %q, want socks5://fallback:1080", got)
	}
	if got := resolveURL(t, env, "https://direct.example/v1/messages"); got != "" {
		t.Fatalf("NO_PROXY bypass = %q, want direct", got)
	}

	// Unmanaged launcher precedence: settings.json wins over probe Env, and probe Unset drops shell HTTPS_PROXY.
	home := t.TempDir()
	profile := filepath.Join(home, ".claude")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"env":{"http_proxy":"http://settings-proxy.example:8080"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pv := NewProbeView(
		map[string]string{"http_proxy": "http://probe-proxy.example:8080"},
		map[string]string{"HTTPS_PROXY": "http://shell-proxy.example:8080"},
		[]string{"HTTPS_PROXY"},
	)
	deps := &fakeProxyEnv{home: home}
	got := ClaudeEffectiveProxyEnv(deps, "custom", t.TempDir(), "", profile, NewCompaction(profile, "https://gateway.example", true, "", &pv))
	if u := resolveURL(t, got, "http://gateway.example/v1/messages"); u != "http://settings-proxy.example:8080" {
		t.Fatalf("settings http_proxy = %q", u)
	}
	if u := resolveURL(t, got, "https://gateway.example/v1/messages"); u != "" {
		t.Fatalf("unset HTTPS_PROXY = %q, want direct", u)
	}
}

func TestCacheWarmBreakerCooldownAndIsolation(t *testing.T) {
	var b CacheWarmBreaker
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b.SetNow(func() time.Time { return now })

	const launcher = "gateway"
	const upstream = "https://upstream.example/private-provider-path"
	route := NewWarmRoute(launcher, upstream)
	const stamp = "stamp-v1"

	var opened atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if b.Trip(route, stamp) {
				opened.Add(1)
			}
		})
	}
	wg.Wait()
	if opened.Load() != 1 || !b.Bypassed(route, stamp) {
		t.Fatalf("concurrent trips opened %d cooldowns", opened.Load())
	}
	for _, other := range []WarmRoute{NewWarmRoute("other", upstream), NewWarmRoute(launcher, "https://other.example")} {
		if b.Bypassed(other, stamp) {
			t.Fatal("cooldown affected another launcher or upstream")
		}
	}

	// Active cooldown must neither extend nor expire 1ns early.
	now = now.Add(CacheWarmCooldown - time.Nanosecond)
	if b.Trip(route, stamp) || !b.Bypassed(route, stamp) {
		t.Fatal("active cooldown was extended or expired early")
	}
	// At exact cooldown boundary, it expires and allows a fresh trip.
	now = now.Add(time.Nanosecond)
	if b.Bypassed(route, stamp) || !b.Trip(route, stamp) {
		t.Fatal("cooldown did not expire and allow a new trip")
	}
	// Updated launcher settings stamp does not inherit a stale cooldown; late trips on older revisions do not displace it.
	const newStamp = "stamp-v2"
	if b.Bypassed(route, newStamp) || !b.Trip(route, newStamp) {
		t.Fatal("updated launcher settings inherited a stale cooldown")
	}
	if !b.Trip(route, "older launcher revision") || !b.Bypassed(route, newStamp) {
		t.Fatal("a late trip from another launcher revision displaced the current cooldown")
	}
	// Disabling clears all active cooldowns and blocks new trips until re-enabled.
	if !b.SetEnabled(false) {
		t.Fatal("SetEnabled(false) should report transition to disabled")
	}
	if b.Bypassed(route, newStamp) || b.Trip(route, newStamp) {
		t.Fatal("disabled breaker retained or opened a cooldown")
	}
	if b.SetEnabled(true) {
		t.Fatal("SetEnabled(true) should not report becameDisabled")
	}
	if b.Bypassed(route, newStamp) || !b.Trip(route, newStamp) {
		t.Fatal("re-enabled breaker retained stale cooldown or blocked new trip")
	}
}

type fakeWarmProxy struct {
	WarmProxy
	discarded bool
}

func (p *fakeWarmProxy) Forget()         {}
func (p *fakeWarmProxy) Close()          {}
func (p *fakeWarmProxy) Discarded() bool { return p.discarded }

// fakeProxyEnv is a home whose settings files are real and whose launchers are the shell's.
type fakeProxyEnv struct{ home string }

func (d *fakeProxyEnv) Home() string { return d.home }
func (d *fakeProxyEnv) ManagedLauncher(string) (proto.ManagedLauncher, bool) {
	return proto.ManagedLauncher{}, false
}
func (d *fakeProxyEnv) ProviderEnv(proto.ManagedLauncher, string, string, bool) map[string]string {
	return nil
}
func (d *fakeProxyEnv) DefaultClaudeDir() string { return filepath.Join(d.home, ".claude") }
func (d *fakeProxyEnv) KeptProbe(context.Context, string) (ProbeView, error) {
	return ProbeView{}, nil
}
func (d *fakeProxyEnv) ManagedEnv(proto.ManagedLauncher) []string  { return nil }
func (d *fakeProxyEnv) EnvClearFor(proto.ManagedLauncher) []string { return nil }
func (d *fakeProxyEnv) MergesNoProxy(proto.ManagedLauncher) bool   { return false }
func (d *fakeProxyEnv) UserNoProxy(proto.ManagedLauncher, string) map[string]string {
	return nil
}
func (d *fakeProxyEnv) WithInheritedNoProxy(own []string, _ func(string) string) []string {
	return own
}
func (d *fakeProxyEnv) EnvList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}
func (d *fakeProxyEnv) WithoutEnv(list, _ []string) []string { return list }
func (d *fakeProxyEnv) ReadSettingsEnvMap(arg, _, _ string) map[string]string {
	if arg == "" {
		return nil
	}
	b, err := os.ReadFile(arg)
	if err != nil {
		return nil
	}
	var doc struct {
		Env map[string]string `json:"env"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return nil
	}
	return doc.Env
}
func (d *fakeProxyEnv) ManagedSettingsProxyLayer(proto.ManagedLauncher, string, string) map[string]string {
	return nil
}
func (d *fakeProxyEnv) ClaudeManagedEnvLayers() []string { return nil }
func (d *fakeProxyEnv) ClaudeEnvLayers(probe ProbeView, ownSettings, profileDir, cwd, home string) ([]map[string]string, map[string]string) {
	read := func(arg, _, _ string) (map[string]string, error) {
		m := d.ReadSettingsEnvMap(arg, cwd, home)
		if m == nil {
			return nil, os.ErrNotExist
		}
		return m, nil
	}
	return ClaudeEnvLayers(NewProbeEnv(nil, probe.Env(), probe.Shell(), probe.Unset()), ownSettings, profileDir, cwd, home, read, func() []string { return nil })
}
func (d *fakeProxyEnv) ProxyEnvKeys() []string { return ProxyEnvKeys() }

func TestAgyWarmUpstreamPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, auth, want string
		env              map[string]string
	}{
		{name: "an API key's channel", auth: "apikey"},
		{name: "a channel of no known kind"},
		{name: "an API key in the environment", auth: "oauth", env: map[string]string{"GEMINI_API_KEY": "example-key"}},
		{name: "Gemini's API", auth: "oauth", env: map[string]string{"PERSONA_AGY_MODEL_PROVIDER": "gemini"}},
		{name: "OpenAI's API", auth: "oauth", env: map[string]string{"PERSONA_AGY_MODEL_PROVIDER": "OpenAI"}},
		{name: "OAuth", auth: "oauth", want: "https://cloudcode-pa.googleapis.com"},
		{name: "OAuth on its own address", auth: "oauth", want: "https://custom.cloudcode.example",
			env: map[string]string{"CLOUD_CODE_URL": "https://custom.cloudcode.example"}},
	} {
		if got, ok := AgyWarmUpstream(tc.auth, tc.env); got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: %q %v, want %q", tc.name, got, ok, tc.want)
		}
	}
}

func TestRecyclesNow(t *testing.T) {
	const failure = "502 upstream request failed"
	p := newProcess(agentexec.ProcessStart{ID: "s1", Agent: "claude"})
	p.turnError = failure
	p.HoldTurn()
	if now, _, _ := p.RecyclesNow(false); now {
		t.Fatal("a working process is recycled")
	}
	p.ReleaseTurn()
	p.turnError = failure
	if now, _, _ := p.RecyclesNow(true); now {
		t.Fatal("a process with a working subagent is recycled")
	}
	if now, got, _ := p.RecyclesNow(false); !now || got != failure {
		t.Fatalf("an idle process: %v, %q; want it recycled with the error it alone knows", now, got)
	}
}
