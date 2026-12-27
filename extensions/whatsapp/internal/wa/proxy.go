package wa

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/proxy"

	"github.com/nwverse/persona/sdk/go/ext"
)

// ProxyConfig holds the resolved proxy configuration from environment variables
// (HTTPS_PROXY / ALL_PROXY / HTTP_PROXY / NO_PROXY) for WhatsApp Web websocket and media requests.
type ProxyConfig struct {
	URL     *url.URL // resolved proxy URL for https://web.whatsapp.com, nil when direct
	EnvFunc func(*url.URL) (*url.URL, error)
}

// ResolveProxyFromEnv reads the current process environment (unlike http.ProxyFromEnvironment
// which caches once per process) and computes the proxy configuration for WhatsApp Web.
func ResolveProxyFromEnv() (ProxyConfig, error) {
	return resolveProxy(os.Getenv)
}

func validateProxyEnvValue(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	if hasUnsafeSingleLineControl(raw) {
		return nil, errors.New("invalid proxy setting: contains unsupported control characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid proxy setting: malformed proxy URL")
	}
	if u.Scheme == "" {
		// Mirror httpproxy's default http:// prefix when a bare host:port is provided.
		u, err = url.Parse("http://" + raw)
		if err != nil {
			return nil, errors.New("invalid proxy setting: malformed proxy URL")
		}
	}
	if err := validateProxyURL(u); err != nil {
		return nil, err
	}
	return u, nil
}

func validateProxyURL(u *url.URL) error {
	if u == nil {
		return nil
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return fmt.Errorf("unsupported proxy scheme %q (expected http, https, socks5, or socks5h)", u.Scheme)
	}
	if u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return errors.New("invalid proxy setting: missing host")
	}
	if portStr := u.Port(); portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return errors.New("invalid proxy setting: invalid port")
		}
	}
	return nil
}

func resolveProxy(getenv func(string) string) (ProxyConfig, error) {
	httpsProxy := firstNonEmpty(getenv("HTTPS_PROXY"), getenv("https_proxy"))
	httpProxy := firstNonEmpty(getenv("HTTP_PROXY"), getenv("http_proxy"))
	allProxy := firstNonEmpty(getenv("ALL_PROXY"), getenv("all_proxy"))
	noProxy := firstNonEmpty(getenv("NO_PROXY"), getenv("no_proxy"))

	if httpsProxy == "" && allProxy != "" {
		httpsProxy = allProxy
	}
	if httpProxy == "" && allProxy != "" {
		httpProxy = allProxy
	}
	if httpsProxy != "" {
		if _, err := validateProxyEnvValue(httpsProxy); err != nil {
			return ProxyConfig{}, err
		}
	}
	if httpProxy != "" && httpProxy != httpsProxy {
		if _, err := validateProxyEnvValue(httpProxy); err != nil {
			return ProxyConfig{}, err
		}
	}
	cfg := httpproxy.Config{
		HTTPProxy:  httpProxy,
		HTTPSProxy: httpsProxy,
		NoProxy:    noProxy,
		CGI:        getenv("REQUEST_METHOD") != "",
	}
	proxyFn := cfg.ProxyFunc()
	waURL := &url.URL{Scheme: "https", Host: "web.whatsapp.com"}
	u, err := proxyFn(waURL)
	if err != nil {
		return ProxyConfig{}, errors.New("invalid proxy setting")
	}
	if u != nil {
		if err := validateProxyURL(u); err != nil {
			return ProxyConfig{}, err
		}
	}
	return ProxyConfig{URL: u, EnvFunc: proxyFn}, nil
}

// ApplyToClient configures a whatsmeow.Client to respect the hub's proxy environment variables.
// When no proxy applies, whatsmeow dials directly.
func (p ProxyConfig) ApplyToClient(cli *whatsmeow.Client) error {
	if cli == nil {
		return nil
	}
	if p.URL == nil {
		cli.SetProxy(nil)
		return nil
	}
	scheme := strings.ToLower(p.URL.Scheme)
	switch scheme {
	case "http", "https":
		fn := p.EnvFunc
		if fn == nil {
			cp := *p.URL
			cli.SetProxy(http.ProxyURL(&cp))
			return nil
		}
		cli.SetProxy(func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil {
				return p.URL, nil
			}
			return fn(req.URL)
		})
		return nil
	case "socks5", "socks5h":
		return cli.SetProxyAddress(p.URL.String())
	default:
		return fmt.Errorf("unsupported proxy scheme %q", p.URL.Scheme)
	}
}

type failingRoundTripper struct {
	err error
}

func (f failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, f.err
}

// HTTPClient returns an *http.Client that honors this proxy configuration (for avatar fetches).
// An invalid non-nil proxy configuration fails closed instead of falling back to direct dialing.
func (p ProxyConfig) HTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
	}
	if p.URL != nil {
		if err := validateProxyURL(p.URL); err != nil {
			return ext.NewSafeHTTPClient(timeout, ext.WithTransport(failingRoundTripper{err: err}))
		}
		scheme := strings.ToLower(p.URL.Scheme)
		switch scheme {
		case "http", "https":
			if p.EnvFunc != nil {
				fn := p.EnvFunc
				tr.Proxy = func(req *http.Request) (*url.URL, error) {
					if req == nil || req.URL == nil {
						return p.URL, nil
					}
					return fn(req.URL)
				}
			} else {
				cp := *p.URL
				tr.Proxy = http.ProxyURL(&cp)
			}
		case "socks5", "socks5h":
			var auth *proxy.Auth
			if p.URL.User != nil {
				pw, _ := p.URL.User.Password()
				auth = &proxy.Auth{User: p.URL.User.Username(), Password: pw}
			}
			sd, err := proxy.SOCKS5("tcp", p.URL.Host, auth, dialer)
			if err != nil {
				return ext.NewSafeHTTPClient(timeout, ext.WithTransport(failingRoundTripper{err: errors.New("invalid socks5 proxy configuration")}))
			}
			cd, ok := sd.(proxy.ContextDialer)
			if !ok {
				return ext.NewSafeHTTPClient(timeout, ext.WithTransport(failingRoundTripper{err: errors.New("socks5 dialer does not support context cancellation")}))
			}
			tr.DialContext = cd.DialContext
		default:
			return ext.NewSafeHTTPClient(timeout, ext.WithTransport(failingRoundTripper{err: fmt.Errorf("unsupported proxy scheme %q", p.URL.Scheme)}))
		}
	}
	return ext.NewSafeHTTPClient(timeout, ext.WithTransport(tr))
}

// Redacted returns a safe, credential-free description of the proxy (empty when direct).
func (p ProxyConfig) Redacted() string {
	if p.URL == nil {
		return ""
	}
	return p.URL.Redacted()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
