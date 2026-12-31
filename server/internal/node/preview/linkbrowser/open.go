package linkbrowser

import (
	"context"
	"errors"
	"net"
	"runtime"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/linkwire"
	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// lookupHostIP is the DNS hook used by validation and the pre-launch consistency check; tests override it.
var lookupHostIP = net.DefaultResolver.LookupIPAddr

// nodeResolver adapts the injectable lookup hook to netaddr.Resolver.
type nodeResolver struct{}

func (nodeResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return lookupHostIP(ctx, host)
}

// requestIDMinLen mirrors the wire schema.
const requestIDMinLen = 8

// dedupTTL is how long a repeated request_id is suppressed. A browser launch itself is asynchronous; this only
// protects against the client or hub retrying the same click while the first launch is in flight.
const dedupTTL = 2 * time.Minute

// request is one native open on this node.
type request struct {
	URL                 string
	RequestID           string
	BrowserID           string
	ProfileID           string
	AllowPrivateNetwork bool
}

// NewRequest builds an open request for callers in other packages. The request record itself stays unexported.
func NewRequest(url, requestID, browserID, profileID string, allowPrivateNetwork bool) request {
	return request{
		URL: url, RequestID: requestID, BrowserID: browserID, ProfileID: profileID,
		AllowPrivateNetwork: allowPrivateNetwork,
	}
}

// List returns the browsers and profiles discovered on this machine, in a stable order.
func List() linkwire.BrowsersListReply {
	bs := discover()
	out := make([]linkwire.BrowserInfo, 0, len(bs))
	for _, b := range bs {
		profiles := make([]linkwire.BrowserProfile, 0, len(b.Profiles))
		for _, p := range b.Profiles {
			profiles = append(profiles, linkwire.BrowserProfile{
				ID:        linkwire.LinkRoutingProfileID(p.ID),
				Name:      p.Name,
				IsDefault: p.IsDefault,
			})
		}
		out = append(out, linkwire.BrowserInfo{
			ID:       linkwire.LinkRoutingBrowserID(b.ID),
			Name:     b.Name,
			Vendor:   linkwire.BrowserVendor(b.Vendor),
			Profiles: profiles,
		})
	}
	return linkwire.BrowsersListReply{Browsers: out}
}

type dedupEntry struct {
	at time.Time
}

var (
	dedupMu sync.Mutex
	dedup   = map[string]dedupEntry{}
)

// reserveRequest records requestID as in-flight. A duplicate within dedupTTL is suppressed. The caller releases the
// reservation when validation or launch fails so a failed request can be retried with the same id.
func reserveRequest(requestID string) bool {
	now := time.Now()
	dedupMu.Lock()
	defer dedupMu.Unlock()
	for id, e := range dedup {
		if now.Sub(e.at) > dedupTTL {
			delete(dedup, id)
		}
	}
	if _, ok := dedup[requestID]; ok {
		return true
	}
	dedup[requestID] = dedupEntry{at: now}
	return false
}

func releaseRequest(requestID string) {
	dedupMu.Lock()
	defer dedupMu.Unlock()
	delete(dedup, requestID)
}

// Open validates the URL and launches the selected browser (or the OS default) with an argv array. It never runs a
// shell. A repeated request_id within dedupTTL is acknowledged without launching again.
func Open(ctx context.Context, req request) error {
	if len(req.RequestID) < requestIDMinLen || len(req.RequestID) > 128 {
		return coded(nodeproto.CodeLinkRequestInvalid, errors.New("request_id is invalid"))
	}
	if reserveRequest(req.RequestID) {
		return nil
	}
	// Keep the reservation only after validation and launch succeed; every failure releases it so the same
	// request_id can be retried after the underlying problem is fixed.
	committed := false
	defer func() {
		if !committed {
			releaseRequest(req.RequestID)
		}
	}()

	dec, err := netaddr.Validate(req.URL, req.AllowPrivateNetwork,
		netaddr.WithRequireResolution(), netaddr.WithResolver(nodeResolver{}))
	if err != nil {
		return mapURLPolicy(err)
	}
	// Close the DNS-rebinding window between validation and the OS browser launch: repeat the lookup and require the
	// same public answer set. The native browser still resolves again for its TLS connection (SNI/Origin cannot be
	// rewritten to an IP); the application's in-app remote browser owns the network-layer binding in PR2.
	if dec.DNSName() {
		second, lookupErr := nodeResolver{}.LookupIPAddr(ctx, dec.Host())
		if lookupErr != nil {
			return mapURLPolicy(netaddr.ErrResolutionFailed)
		}
		if err := dec.CheckResolution(second, req.AllowPrivateNetwork); err != nil {
			return mapURLPolicy(err)
		}
	}
	// The validated canonical URL (IDNA/dot normalization) is what the browser receives; query/fragment are never logged.
	canonicalURL := dec.CanonicalURL()

	bs := discover()
	var browser *browser
	if req.BrowserID != "" {
		for i := range bs {
			if bs[i].ID == req.BrowserID {
				browser = &bs[i]
				break
			}
		}
		if browser == nil {
			return coded(nodeproto.CodeBrowserUnknown, errors.New("the requested browser is not installed or discovered on this machine"))
		}
	}

	var profile *profile
	if req.ProfileID != "" {
		if browser == nil {
			// A profile id without a browser id is meaningless: resolve against the default browser family below.
			return coded(nodeproto.CodeBrowserUnknown, errors.New("a profile was requested without a browser"))
		}
		for i := range browser.Profiles {
			if browser.Profiles[i].ID == req.ProfileID {
				profile = &browser.Profiles[i]
				break
			}
		}
		if profile == nil {
			return coded(nodeproto.CodeBrowserUnknown, errors.New("the requested browser profile is not discovered on this machine"))
		}
	}

	exe, args, err := buildLaunch(browser, profile, canonicalURL)
	if err != nil {
		return coded(nodeproto.CodeBrowserUnavailable, err)
	}
	if err := launchBrowser(ctx, exe, args); err != nil {
		return coded(nodeproto.CodeBrowserLaunchFailed, err)
	}
	committed = true
	return nil
}

// buildLaunch resolves the executable and argv for the chosen browser. The URL is always a single argv element.
func buildLaunch(browser *browser, profile *profile, rawURL string) (string, []string, error) {
	if browser == nil {
		return defaultBrowserCommand(rawURL)
	}
	switch {
	case browser.Firefox:
		args := []string{}
		if profile != nil && profile.LaunchName != "" {
			args = append(args, "-P", profile.LaunchName)
		}
		args = append(args, rawURL)
		return browser.Exe, args, nil
	default: // Chromium family
		args := []string{}
		if browser.DataDir != "" {
			args = append(args, "--user-data-dir="+browser.DataDir)
		}
		dir := "Default"
		if profile != nil && profile.Dir != "" {
			dir = profile.Dir
		}
		args = append(args, "--profile-directory="+dir)
		args = append(args, rawURL)
		return browser.Exe, args, nil
	}
}

// defaultBrowserCommand returns the OS native open command for the default browser.
func defaultBrowserCommand(rawURL string) (string, []string, error) {
	return defaultBrowserCommandFor(runtime.GOOS, rawURL)
}

// defaultBrowserCommandFor is the platform switch extracted for tests on every GOOS.
func defaultBrowserCommandFor(goos, rawURL string) (string, []string, error) {
	switch goos {
	case "darwin":
		return "open", []string{rawURL}, nil
	case "windows":
		return "rundll32.exe", []string{"url.dll,FileProtocolHandler", rawURL}, nil
	default:
		return "xdg-open", []string{rawURL}, nil
	}
}

func mapURLPolicy(err error) error {
	switch {
	case errors.Is(err, netaddr.ErrMetadataBlocked):
		return coded(nodeproto.CodeLinkMetadataBlocked, err)
	case errors.Is(err, netaddr.ErrPrivateBlocked):
		return coded(nodeproto.CodeLinkPrivateNetwork, err)
	default:
		return coded(nodeproto.CodeLinkURLInvalid, err)
	}
}

func coded(code string, err error) error {
	return &rpc.Error{Code: code, Message: err.Error()}
}
