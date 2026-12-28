package netdiag

import (
	"cmp"
	"github.com/nwverse/persona/server/internal/netproxy"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// System-proxy and login-shell-proxy discovery, validation and environment merging. The OS/shell IO that
// reads these settings stays in the node root (sysproxy.go and its platform readers); this file holds the
// pure parsing, allowlisting and env-merge core so the rules are testable without a host and shared by
// the node command layer.

const (
	ShellProxyBegin = "\x01persona-shell-proxy-begin\x01"
	ShellProxyEnd   = "\x01persona-shell-proxy-end\x01"
	// ShellProxyMaxOutput bounds stdout retained from the login-shell probe so noisy rc loops cannot balloon memory.
	ShellProxyMaxOutput = 1 << 20
)

// SystemProxy holds validated OS-level proxy URLs and NO_PROXY exceptions.
type SystemProxy struct {
	HTTP                   string
	HTTPS                  string
	SOCKS                  string
	Exceptions             []string
	ExcludeSimpleHostnames bool
}

// HasProxy reports whether any manual proxy URL is set.
func (p SystemProxy) HasProxy() bool {
	return p.HTTP != "" || p.HTTPS != "" || p.SOCKS != ""
}

// ApplySystemProxyEnv merges validated system proxy settings into base without mutating base.
func ApplySystemProxyEnv(base []string, p SystemProxy) []string {
	if !p.HasProxy() || HasExplicitProxyEnv(base) {
		return base
	}
	env := slices.Clone(base)
	if p.HTTP != "" {
		env = SetEnvVar(env, "HTTP_PROXY", p.HTTP)
		env = SetEnvVar(env, "http_proxy", p.HTTP)
	}
	if p.HTTPS != "" {
		env = SetEnvVar(env, "HTTPS_PROXY", p.HTTPS)
		env = SetEnvVar(env, "https_proxy", p.HTTPS)
	}
	if p.SOCKS != "" {
		env = SetEnvVar(env, "ALL_PROXY", p.SOCKS)
		env = SetEnvVar(env, "all_proxy", p.SOCKS)
	}
	noProxy := netproxy.MergeNoProxy(LastEnvValue(env, "NO_PROXY"), LastEnvValue(env, "no_proxy"))
	noProxy = netproxy.MergeNoProxy(noProxy, netproxy.LoopbackNoProxy)
	if len(p.Exceptions) > 0 {
		noProxy = netproxy.MergeNoProxy(noProxy, strings.Join(p.Exceptions, ","))
	}
	if p.ExcludeSimpleHostnames {
		if host := SimpleGatewayHost(LastEnvValue(env, "GOOGLE_GEMINI_BASE_URL")); host != "" {
			noProxy = netproxy.MergeNoProxy(noProxy, host)
		}
	}
	env = SetEnvVar(env, "NO_PROXY", noProxy)
	env = SetEnvVar(env, "no_proxy", noProxy)
	return env
}

// HasExplicitProxyEnv reports whether env explicitly names any HTTP/HTTPS/ALL proxy variable, even with an empty
// value (e.g. a launchd plist or managed launcher clearing a proxy with `HTTPS_PROXY=`).
func HasExplicitProxyEnv(env []string) bool {
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && slices.Contains(ProxyVars, k) {
			return true
		}
	}
	return false
}

// LastEnvValue returns the last value set for exact variable name key in env, or "" if absent.
func LastEnvValue(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], prefix); ok {
			return v
		}
	}
	return ""
}

// SetEnvVar returns a new slice with key set to value, deduplicating any repeated entries for key.
func SetEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

// SimpleGatewayHost extracts a validated single-label hostname (no dots, not an IP) from a configured gateway URL,
// used when macOS `ExcludeSimpleHostnames` is enabled so local single-label gateways stay direct.
func SimpleGatewayHost(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, ".:") || !netproxy.IsValidHostname(host) {
		return ""
	}
	return host
}

// ParseScutilProxy parses the text output of macOS `/usr/sbin/scutil --proxy`.
// Only top-level HTTP/HTTPS/SOCKS entries and top-level `ExceptionsList` entries are read; nested dictionaries such
// as `__SCOPED__` are ignored so per-interface overrides cannot clobber top-level values. When PAC or WPAD is
// enabled (`ProxyAutoConfigEnable` or `ProxyAutoDiscoveryEnable`), manual proxies are skipped because macOS routes
// through PAC first.
func ParseScutilProxy(out string) SystemProxy {
	top := map[string]string{}
	var rawExceptions []string

	depth := 0
	inExceptions := false
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.Trim(line, " \t")
		if trimmed == "" {
			continue
		}
		if trimmed == "}" {
			if depth > 0 {
				depth--
			}
			if depth < 2 {
				inExceptions = false
			}
			continue
		}
		if depth == 0 {
			if strings.HasSuffix(trimmed, "{") && !strings.HasSuffix(trimmed, "{}") {
				depth = 1
			}
			continue
		}
		k, v, ok := strings.Cut(trimmed, ":")
		if !ok {
			if strings.HasSuffix(trimmed, "{") && !strings.HasSuffix(trimmed, "{}") {
				depth++
			}
			continue
		}
		key := strings.Trim(k, " \t")
		val := strings.Trim(v, " \t")
		if strings.HasSuffix(val, "{") && !strings.HasSuffix(val, "{}") {
			depth++
			if depth == 2 && key == "ExceptionsList" && strings.HasPrefix(val, "<array>") {
				inExceptions = true
			}
			continue
		}
		if depth == 1 {
			if !strings.HasSuffix(val, "{}") {
				top[key] = val
			}
			continue
		}
		if depth == 2 && inExceptions && netproxy.IsASCIIUint(key) && val != "" {
			rawExceptions = append(rawExceptions, val)
		}
	}

	if top["ProxyAutoConfigEnable"] == "1" || top["ProxyAutoDiscoveryEnable"] == "1" {
		return SystemProxy{}
	}

	var p SystemProxy
	if top["HTTPEnable"] == "1" {
		p.HTTP = FormatProxyURL("http", top["HTTPProxy"], top["HTTPPort"])
	}
	if top["HTTPSEnable"] == "1" {
		// macOS "Secure Web Proxy (HTTPS)" uses HTTP CONNECT on the configured proxy host:port.
		p.HTTPS = FormatProxyURL("http", top["HTTPSProxy"], top["HTTPSPort"])
	}
	if top["SOCKSEnable"] == "1" {
		p.SOCKS = FormatProxyURL("socks5h", top["SOCKSProxy"], top["SOCKSPort"])
	}
	p.ExcludeSimpleHostnames = top["ExcludeSimpleHostnames"] == "1"
	if len(rawExceptions) > 0 {
		seen := make(map[string]bool, len(rawExceptions))
		for _, item := range rawExceptions {
			norm := NormalizeNoProxyException(item)
			if norm == "" {
				continue
			}
			low := strings.ToLower(norm)
			if !seen[low] {
				seen[low] = true
				p.Exceptions = append(p.Exceptions, norm)
			}
		}
	}
	return p
}

// FormatProxyURL validates host and port and builds `<scheme>://<host>:<port>` (bracketing IPv6 literals).
// Returns "" on any invalid host, invalid port, or control/URL-breaking character.
func FormatProxyURL(scheme, rawHost, rawPort string) string {
	host := strings.Trim(rawHost, " \t")
	portStr, ok := netproxy.ParseValidPort(strings.Trim(rawPort, " \t"))
	if !ok || host == "" || netproxy.HasUnsafeASCII(host) {
		return ""
	}
	bracketed := strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]")
	if bracketed {
		host = host[1 : len(host)-1]
		if host == "" {
			return ""
		}
	}
	var formattedHost string
	if addr, err := netip.ParseAddr(host); err == nil {
		if bracketed && !addr.Is6() {
			return ""
		}
		if addr.Is6() && addr.Zone() != "" {
			if !netproxy.IsValidIPv6Zone(addr.Zone()) {
				return ""
			}
			formattedHost = addr.WithZone("").String() + "%25" + addr.Zone()
		} else {
			formattedHost = addr.String()
		}
	} else {
		if bracketed || !netproxy.IsValidHostname(host) {
			return ""
		}
		formattedHost = host
	}
	rawURL := scheme + "://" + net.JoinHostPort(formattedHost, portStr)
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != scheme || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return rawURL
}

// NormalizeNoProxyException converts one macOS scutil `ExceptionsList` item into a safe `NO_PROXY` token, or "" to
// drop macOS-specific tokens (`<local>`), bare exact domains (which Go's `NO_PROXY` would silently widen to match all
// subdomains), and malformed entries. Only wildcard suffixes (`*.domain` / `.domain`), `*`, IP literals/CIDRs, and
// `localhost` are exported.
func NormalizeNoProxyException(raw string) string {
	return netproxy.NormalizeNoProxyToken(raw, false)
}

// netproxy.NormalizeNoProxyToken validates and normalizes one `NO_PROXY` token using a strict allowlist of `*`, IP literals,
// CIDRs (including macOS shorthand IPv4 CIDRs), optional `:port`, wildcard suffixes (`*.domain` -> `.domain`),
// netproxy.IsValidNoProxySuffixOrLocalhost accepts only explicit wildcard domain suffixes (`.domain`, converted from `*.domain`)
// and `localhost`; bare domains like `example.org` are rejected so Go's `NO_PROXY` does not widen exact macOS host
// ShellProxy holds validated proxy URLs and NO_PROXY lists exported by the user's login shell. The paired fields keep
// the upper- and lower-case spellings distinct until ApplyShellProxyEnv merges them.
type ShellProxy struct {
	HTTPProxy       string
	HTTPProxyLower  string
	HTTPSProxy      string
	HTTPSProxyLower string
	ALLProxy        string
	ALLProxyLower   string
	NoProxy         string
	NoProxyLower    string
}

// HasProxy reports whether any proxy URL is set in either spelling.
func (p ShellProxy) HasProxy() bool {
	return p.HTTPProxy != "" || p.HTTPProxyLower != "" ||
		p.HTTPSProxy != "" || p.HTTPSProxyLower != "" ||
		p.ALLProxy != "" || p.ALLProxyLower != ""
}

func (p ShellProxy) sanitized() ShellProxy {
	return ShellProxy{
		HTTPProxy:       netproxy.ValidateShellProxyURL(p.HTTPProxy),
		HTTPProxyLower:  netproxy.ValidateShellProxyURL(p.HTTPProxyLower),
		HTTPSProxy:      netproxy.ValidateShellProxyURL(p.HTTPSProxy),
		HTTPSProxyLower: netproxy.ValidateShellProxyURL(p.HTTPSProxyLower),
		ALLProxy:        netproxy.ValidateShellProxyURL(p.ALLProxy),
		ALLProxyLower:   netproxy.ValidateShellProxyURL(p.ALLProxyLower),
		NoProxy:         netproxy.SanitizeShellNoProxy(p.NoProxy),
		NoProxyLower:    netproxy.SanitizeShellNoProxy(p.NoProxyLower),
	}
}

// ApplyShellProxyEnv merges validated login-shell proxy variables into base without mutating base, syncing uppercase
// and lowercase spellings and keeping loopback addresses excluded via NO_PROXY / no_proxy.
func ApplyShellProxyEnv(base []string, p ShellProxy) []string {
	p = p.sanitized()
	if !p.HasProxy() || HasExplicitProxyEnv(base) {
		return base
	}
	env := slices.Clone(base)
	if upper, lower := cmp.Or(p.HTTPProxy, p.HTTPProxyLower), cmp.Or(p.HTTPProxyLower, p.HTTPProxy); upper != "" {
		env = SetEnvVar(env, "HTTP_PROXY", upper)
		env = SetEnvVar(env, "http_proxy", lower)
	}
	if upper, lower := cmp.Or(p.HTTPSProxy, p.HTTPSProxyLower), cmp.Or(p.HTTPSProxyLower, p.HTTPSProxy); upper != "" {
		env = SetEnvVar(env, "HTTPS_PROXY", upper)
		env = SetEnvVar(env, "https_proxy", lower)
	}
	if upper, lower := cmp.Or(p.ALLProxy, p.ALLProxyLower), cmp.Or(p.ALLProxyLower, p.ALLProxy); upper != "" {
		env = SetEnvVar(env, "ALL_PROXY", upper)
		env = SetEnvVar(env, "all_proxy", lower)
	}
	noProxy := netproxy.MergeNoProxy(LastEnvValue(env, "NO_PROXY"), LastEnvValue(env, "no_proxy"))
	noProxy = netproxy.MergeNoProxy(noProxy, netproxy.LoopbackNoProxy)
	if shellNoProxy := netproxy.MergeNoProxy(p.NoProxy, p.NoProxyLower); shellNoProxy != "" {
		noProxy = netproxy.MergeNoProxy(noProxy, shellNoProxy)
	}
	env = SetEnvVar(env, "NO_PROXY", noProxy)
	env = SetEnvVar(env, "no_proxy", noProxy)
	return env
}

// ShellProxyTailBuffer retains at most max bytes from the end of a stream without allocating past max, so noisy rc
// startup output cannot balloon memory while still preserving the trailing framed proxy markers.
type ShellProxyTailBuffer struct {
	max  int
	buf  []byte
	pos  int
	full bool
}

// NewShellProxyTailBuffer creates a tail buffer retaining at most max bytes.
func NewShellProxyTailBuffer(max int) *ShellProxyTailBuffer {
	return &ShellProxyTailBuffer{max: max}
}

func (b *ShellProxyTailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.max <= 0 || n == 0 {
		return n, nil
	}
	if n >= b.max {
		if len(b.buf) != b.max {
			b.buf = make([]byte, b.max)
		}
		copy(b.buf, p[n-b.max:])
		b.pos, b.full = 0, true
		return n, nil
	}
	if !b.full {
		rem := b.max - len(b.buf)
		if n <= rem {
			b.buf = append(b.buf, p...)
			if len(b.buf) == b.max {
				b.pos, b.full = 0, true
			}
			return n, nil
		}
		b.buf = append(b.buf, p[:rem]...)
		b.full = true
		b.pos = 0
		p = p[rem:]
	}
	first := copy(b.buf[b.pos:], p)
	b.pos = (b.pos + first) % b.max
	if first < len(p) {
		second := copy(b.buf[b.pos:], p[first:])
		b.pos = (b.pos + second) % b.max
	}
	return n, nil
}

func (b *ShellProxyTailBuffer) String() string {
	if !b.full {
		return string(b.buf)
	}
	out := make([]byte, b.max)
	first := copy(out, b.buf[b.pos:])
	copy(out[first:], b.buf[:b.pos])
	return string(out)
}

// ParseShellProxyOutput extracts and validates only the eight allowlisted proxy variables from the login-shell probe's
// framed output. Incomplete frames and unknown variable names are ignored.
func ParseShellProxyOutput(out string) ShellProxy {
	i := strings.LastIndex(out, ShellProxyBegin)
	if i < 0 {
		return ShellProxy{}
	}
	body, _, complete := strings.Cut(out[i+len(ShellProxyBegin):], ShellProxyEnd)
	if !complete {
		return ShellProxy{}
	}
	var p ShellProxy
	for _, entry := range strings.Split(body, "\x00") {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch k {
		case "HTTP_PROXY":
			p.HTTPProxy = netproxy.ValidateShellProxyURL(v)
		case "http_proxy":
			p.HTTPProxyLower = netproxy.ValidateShellProxyURL(v)
		case "HTTPS_PROXY":
			p.HTTPSProxy = netproxy.ValidateShellProxyURL(v)
		case "https_proxy":
			p.HTTPSProxyLower = netproxy.ValidateShellProxyURL(v)
		case "ALL_PROXY":
			p.ALLProxy = netproxy.ValidateShellProxyURL(v)
		case "all_proxy":
			p.ALLProxyLower = netproxy.ValidateShellProxyURL(v)
		case "NO_PROXY":
			p.NoProxy = netproxy.SanitizeShellNoProxy(v)
		case "no_proxy":
			p.NoProxyLower = netproxy.SanitizeShellNoProxy(v)
		}
	}
	return p
}

// netproxy.ValidateShellProxyURL validates a proxy URL (or bare `host:port`) exported by a shell profile, allowing standard
// HTTP/HTTPS/SOCKS proxy schemes and optional userinfo while rejecting control/whitespace bytes, unsupported schemes,
// netproxy.SanitizeShellNoProxy filters a login-shell NO_PROXY / no_proxy list to validated comma-separated host, suffix, IP,
