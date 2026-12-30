package syncread

import (
	"encoding/json"
	"log"
	"net/url"
	"os"
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
)

type SiteConfig = wire.SiteConfig

func denySites(reason string) Sites {
	log.Printf("event=sync_sites_disabled reason=%s", reason)
	return Sites{}
}

// Sites is the local document site policy for one binding. Its zero value permits no links.
type Sites struct {
	hosts []string
}

// BindingSites reads exact host names keyed by the stable account binding. The API endpoint,
// message text and search results cannot establish tenant ownership.
func BindingSites(b Binding) Sites {
	cfg := b.SiteConfig
	if cfg == nil {
		cfg = &SiteConfig{Sites: os.Getenv("PERSONA_LARKSYNC_SITES"), DenyHosts: os.Getenv("PERSONA_LARKSYNC_DENY_HOSTS")}
	}
	if cfg.Sites == "" {
		return denySites("missing_sites")
	}
	var sites map[string][]string
	if json.Unmarshal([]byte(cfg.Sites), &sites) != nil || sites == nil {
		return denySites("invalid_sites")
	}
	if b.Key == "" || b.AccountID == "" || len(sites[b.Key]) == 0 {
		return denySites("missing_binding")
	}
	var denied []string
	if raw := cfg.DenyHosts; raw != "" {
		for _, suffix := range strings.Split(raw, ",") {
			host := siteHost(strings.TrimPrefix(strings.TrimSpace(suffix), "."))
			if host == "" {
				return denySites("invalid_deny_hosts")
			}
			denied = append(denied, host)
		}
	}
	var allowed Sites
nextHost:
	for _, name := range sites[b.Key] {
		host := siteHost(name)
		if host == "" {
			return denySites("invalid_site")
		}
		for _, suffix := range denied {
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
				continue nextHost
			}
		}
		allowed.hosts = append(allowed.hosts, host)
	}
	if len(allowed.hosts) == 0 {
		return denySites("all_sites_denied")
	}
	return allowed
}

func siteHost(name string) string {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	if name == "" || len(name) > 253 {
		return ""
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return ""
			}
		}
	}
	return name
}

// Allows checks the authority before any object token is used.
func (s Sites) Allows(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != u.Hostname() {
		return false
	}
	for _, host := range s.hosts {
		if strings.EqualFold(u.Host, host) {
			return true
		}
	}
	return false
}

func (s Sites) link(raw string) (string, string, bool) {
	if !s.Allows(raw) {
		return "", "", false
	}
	typ, tok, ok := syncalgo.SiteLink(raw)
	return string(typ), tok, ok
}
