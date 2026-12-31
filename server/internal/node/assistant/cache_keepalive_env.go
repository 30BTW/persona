package assistant

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/net/http/httpproxy"

	"github.com/nwverse/persona/server/internal/identity"
)

// Wave 12-2 cache-keepalive proxy environment helpers. These functions carry
// no Node state; the launcher-settings reads and writes they need are narrow
// ports implemented by the node root adapter.

// CacheProxyLoopbackNoProxy exempts the local cache-warm reverse proxy from
// HTTP(S)/ALL_PROXY.
const CacheProxyLoopbackNoProxy = "127.0.0.1,localhost"

// CacheWarmProxyFunc builds an http.Transport Proxy function from the resolved
// launcher proxy environment, reading lower-case spellings first (as Claude
// Code's runtime does) and honoring ALL_PROXY as fallback when scheme-specific
// proxies do not apply.
func CacheWarmProxyFunc(env map[string]string) func(*http.Request) (*url.URL, error) {
	httpProxy := strings.TrimSpace(cmp.Or(env["http_proxy"], env["HTTP_PROXY"]))
	httpsProxy := strings.TrimSpace(cmp.Or(env["https_proxy"], env["HTTPS_PROXY"]))
	allProxy := strings.TrimSpace(cmp.Or(env["all_proxy"], env["ALL_PROXY"]))
	noProxy := strings.TrimSpace(cmp.Or(env["no_proxy"], env["NO_PROXY"]))
	cfg := &httpproxy.Config{
		HTTPProxy:  httpProxy,
		HTTPSProxy: httpsProxy,
		NoProxy:    noProxy,
	}
	base := cfg.ProxyFunc()
	var allBase func(*url.URL) (*url.URL, error)
	if allProxy != "" {
		allCfg := &httpproxy.Config{
			HTTPProxy:  allProxy,
			HTTPSProxy: allProxy,
			NoProxy:    noProxy,
		}
		allBase = allCfg.ProxyFunc()
	}
	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		p, err := base(req.URL)
		if err != nil || p != nil {
			return p, err
		}
		if allBase != nil {
			return allBase(req.URL)
		}
		return nil, nil
	}
}

// IsLoopbackBaseURL reports whether raw names a plain-HTTP loopback base URL.
func IsLoopbackBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// EnvListToMap converts NAME=value entries to a map (the last assignment wins).
func EnvListToMap(list []string) map[string]string {
	out := make(map[string]string, len(list))
	for _, kv := range list {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

// ResolveProxyEnvFromLayers resolves the proxy keys through settings layers in
// order, falling back to the process/shell base environment.
func ResolveProxyEnvFromLayers(layers []map[string]string, base map[string]string, keys []string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		set := false
		for _, layer := range layers {
			if layer == nil {
				continue
			}
			if v, ok := layer[k]; ok {
				out[k] = v
				set = true
				break
			}
		}
		if !set {
			if v, ok := base[k]; ok {
				out[k] = v
			}
		}
	}
	return out
}

// CacheSettingsDoc is the JSON settings object applyCacheProxyNoProxy edits.
// The node root parses the launcher settings (whose values may be arbitrary
// JSON) into this document through the port; unknown keys round-trip.
type CacheSettingsDoc interface {
	// BaseURL returns the env ANTHROPIC_BASE_URL string ("" when absent or not a string).
	BaseURL() string
	// EnvString returns an env value as a string ("" when absent or not a string).
	EnvString(key string) string
	// SetEnvString sets an env value to a JSON string.
	SetEnvString(key, value string)
	// Marshal re-encodes the full settings document.
	Marshal() ([]byte, error)
}

// CacheSettingsPort is the node-side access to launcher settings and the
// root proxy-list seams.
type CacheSettingsPort interface {
	SettingsArgIndex(argv []string) (path string, index int)
	ReadSettings(arg string) (CacheSettingsDoc, error)
	WriteModelSettings(dir, kind string, out []byte) (string, error)
	AddNoProxy(ours string, lookup func(string) string) (upper, lower string)
	MergeNoProxy(a, b string) string
}

type cacheSettingsDoc struct {
	root map[string]json.RawMessage
	env  map[string]json.RawMessage
}

// ParseCacheSettings decodes a launcher settings document while preserving
// every unknown key as raw JSON.
func ParseCacheSettings(b []byte) (CacheSettingsDoc, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(b, &root); err != nil {
		return nil, err
	}
	if root == nil {
		root = map[string]json.RawMessage{}
	}
	env := map[string]json.RawMessage{}
	if raw, ok := root["env"]; ok {
		_ = json.Unmarshal(raw, &env)
		if env == nil {
			env = map[string]json.RawMessage{}
		}
	}
	return &cacheSettingsDoc{root: root, env: env}, nil
}

func (d *cacheSettingsDoc) BaseURL() string { return d.EnvString("ANTHROPIC_BASE_URL") }

func (d *cacheSettingsDoc) EnvString(key string) string {
	raw, ok := d.env[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func (d *cacheSettingsDoc) SetEnvString(key, value string) {
	b, _ := json.Marshal(value)
	d.env[key] = b
}

func (d *cacheSettingsDoc) Marshal() ([]byte, error) {
	envRaw, err := json.Marshal(d.env)
	if err != nil {
		return nil, err
	}
	d.root["env"] = envRaw
	return json.Marshal(d.root)
}

// envValue is k's value in env as claude will see it: syscall.Exec passes env
// as it is, and getenv takes the first.
func cacheEnvValue(env []string, k string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			return kv[len(k)+1:]
		}
	}
	return ""
}

// ApplyCacheProxyNoProxy keeps loopback addresses out of HTTP_PROXY/ALL_PROXY
// when `personad launch` starts a managed Claude assistant whose generated
// settings point ANTHROPIC_BASE_URL at the local cache-warm proxy. It also
// preserves shell-only NO_PROXY entries for launchers that follow the shell's
// proxy instead of pinning their own bypass list.
func ApplyCacheProxyNoProxy(port CacheSettingsPort, argv, env, clear []string, noProxyMerge map[string]string, nodeDir string, lookup func(string) string) ([]string, []string, error) {
	path, index := port.SettingsArgIndex(argv)
	if path == "" || filepath.Dir(path) != filepath.Join(nodeDir, "launcher-settings") {
		return argv, env, nil
	}
	settings, err := port.ReadSettings(path)
	if err != nil {
		return argv, env, nil
	}
	if !IsLoopbackBaseURL(settings.BaseURL()) {
		return argv, env, nil
	}
	upper, lower := port.AddNoProxy(CacheProxyLoopbackNoProxy, func(k string) string { return cacheEnvValue(env, k) })
	env = identity.Environment(env, "NO_PROXY="+upper, "no_proxy="+lower)

	inheritsShellNoProxy := noProxyMerge != nil || !slices.Contains(clear, "NO_PROXY")
	if !inheritsShellNoProxy || lookup == nil {
		return argv, env, nil
	}
	changed := false
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if noProxyMerge != nil && noProxyMerge[key] != "" {
			continue
		}
		shellVal := lookup(key)
		if shellVal == "" {
			other := "no_proxy"
			if key == "no_proxy" {
				other = "NO_PROXY"
			}
			if noProxyMerge == nil || noProxyMerge[other] == "" {
				shellVal = lookup(other)
			}
		}
		if shellVal == "" {
			continue
		}
		cur := settings.EnvString(key)
		// When the launcher sets no bypass list of its own (noProxyMerge == nil),
		// only add shell entries if no higher settings layer already provided one.
		if noProxyMerge == nil && cur != "" && cur != CacheProxyLoopbackNoProxy {
			continue
		}
		if next := port.MergeNoProxy(cur, shellVal); next != cur {
			settings.SetEnvString(key, next)
			changed = true
		}
	}
	if !changed {
		return argv, env, nil
	}
	out, err := settings.Marshal()
	if err != nil {
		return nil, nil, errors.New("cannot encode Claude settings for cache proxy no_proxy")
	}
	path, err = port.WriteModelSettings(nodeDir, "cache-noproxy", out)
	if err != nil {
		return nil, nil, err
	}
	argv = slices.Clone(argv)
	if strings.HasPrefix(argv[index], "--settings=") {
		path = "--settings=" + path
	}
	argv[index] = path
	return argv, env, nil
}
