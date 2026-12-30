package push

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/relayproto"
)

const (
	RouteDirect      = "direct"
	RouteRelay       = "relay"
	RouteNone        = "none"
	ReasonNoToken    = "no_token"
	ReasonRelayFail  = "relay_failed"
	ReasonNoRelay    = "no_relay"
	ReasonNoKey      = "no_push_key"
	RelayErrorMaxLen = 300
)

// NewUnifiedPushClient returns an HTTP client for outbound UnifiedPush delivery that refuses
// non-public IP resolutions (SSRF protection) and HTTP redirects.
func NewUnifiedPushClient() *http.Client {
	tr := apns.NewTransport()
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, errors.New("unifiedpush: host resolved to no addresses")
		}
		for _, ip := range ips {
			if !IsPublicIP(ip) {
				return nil, fmt.Errorf("unifiedpush: refusing non-public address %s", ip)
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
	return &http.Client{
		Timeout:   20 * time.Second,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("unifiedpush redirects are not allowed")
		},
	}
}

// ValidUnifiedPushEndpointWithLoopback validates raw, optionally allowing loopback HTTP/HTTPS endpoints in tests.
func ValidUnifiedPushEndpointWithLoopback(raw string, allowLoopback bool) bool {
	if ValidUnifiedPushEndpoint(raw) {
		return true
	}
	if !allowLoopback {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
}

// NormalizeDevicePush normalizes push transport fields on a device registration before persistence.
func NormalizeDevicePush(d *db.Device, allowLoopback bool, logf func(string, ...any)) {
	d.PushService = strings.ToLower(strings.TrimSpace(d.PushService))
	switch d.PushService {
	case "", relayproto.ServiceAPNs:
		d.PushService = ""
		d.PushToken, d.PushEndpoint = "", ""
	case relayproto.ServiceFCM:
		d.APNSToken, d.APNSEnv, d.PushEndpoint = "", "", ""
		if d.PushToken != "" && !relayproto.ValidFCMToken(d.PushToken) {
			logf("device %s: ignoring invalid fcm push_token", d.Name)
			d.PushToken, d.RelayGrant = "", ""
		}
	case relayproto.ServiceUnifiedPush:
		d.APNSToken, d.APNSEnv, d.PushToken, d.RelayURL, d.RelayGrant = "", "", "", "", ""
		d.PushEndpoint = strings.TrimSpace(d.PushEndpoint)
		if d.PushEndpoint != "" && !ValidUnifiedPushEndpointWithLoopback(d.PushEndpoint, allowLoopback) {
			logf("device %s: ignoring unifiedpush endpoint", d.Name)
			d.PushEndpoint = ""
		}
	default:
		logf("device %s: ignoring unknown push_service %q", d.Name, d.PushService)
		d.PushService, d.PushToken, d.PushEndpoint = "", "", ""
	}
	d.RelayURL = strings.TrimRight(d.RelayURL, "/")
	if d.RelayURL != "" && !ValidRelayURL(d.RelayURL) {
		logf("device %s: ignoring relay url %q", d.Name, d.RelayURL)
		d.RelayURL, d.RelayGrant = "", ""
	}
	if d.RelayGrant != "" {
		d.RelayError = ""
	}
	d.RelayError = ClipRelayError(d.RelayError)
}

// RouteFor computes a device's current push route and reports whether it is active (so callers attach failure state).
func RouteFor(d db.Device, direct, relayed, privateOnly bool) (Route, bool) {
	switch d.PushService {
	case relayproto.ServiceUnifiedPush:
		switch {
		case d.PushEndpoint == "":
			return Route{Route: RouteNone, Reason: ReasonNoToken}, false
		case privateOnly:
			return Route{Route: RouteNone, Reason: ReasonNoRelay}, false
		case d.PushKey == "":
			return Route{Route: RouteNone, Reason: ReasonNoKey}, false
		default:
			return Route{Route: RouteDirect}, true
		}
	case relayproto.ServiceFCM:
		if d.PushToken == "" {
			return Route{Route: RouteNone, Reason: ReasonNoToken}, false
		}
		if relayed {
			return Route{Route: RouteRelay}, true
		}
		return relayFailureRoute(d), false
	default:
		switch {
		case d.APNSToken == "":
			return Route{Route: RouteNone, Reason: ReasonNoToken}, false
		case direct:
			return Route{Route: RouteDirect}, true
		case relayed:
			return Route{Route: RouteRelay}, true
		default:
			return relayFailureRoute(d), false
		}
	}
}

func relayFailureRoute(d db.Device) Route {
	switch {
	case d.RelayError != "":
		detail := d.RelayError
		if d.RelayURL != "" {
			detail += " (relay " + d.RelayURL + ")"
		}
		return Route{Route: RouteNone, Reason: ReasonRelayFail, Detail: detail}
	case d.RelayURL != "" && d.RelayGrant != "":
		return Route{Route: RouteNone, Reason: ReasonRelayFail, Detail: "no push key"}
	default:
		return Route{Route: RouteNone, Reason: ReasonNoRelay}
	}
}

// PostUnifiedPushOnce posts raw HPKE-sealed bytes to a UnifiedPush distributor endpoint.
// Returns (gone, status, err): status == 0 indicates a transport/network error, status == -1 indicates local refusal.
func PostUnifiedPushOnce(client *http.Client, endpoint, pushType, priority, topic string, sealed []byte) (bool, int, error) {
	hr, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(sealed))
	if err != nil {
		return false, -1, err
	}
	hr.Header.Set("Content-Type", "application/octet-stream")
	if pushType == "background" {
		hr.Header.Set("TTL", "3600")
		hr.Header.Set("Urgency", "normal")
	} else {
		hr.Header.Set("TTL", "86400")
		if priority == "5" {
			hr.Header.Set("Urgency", "normal")
		} else {
			hr.Header.Set("Urgency", "high")
		}
	}
	if topic != "" {
		hr.Header.Set("Topic", topic)
	}
	if client == nil {
		client = NewUnifiedPushClient()
	}
	resp, err := client.Do(hr)
	if err != nil {
		return false, 0, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return false, resp.StatusCode, nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return true, resp.StatusCode, nil
	default:
		return false, resp.StatusCode, fmt.Errorf("unifiedpush status %d", resp.StatusCode)
	}
}

// ClipRelayError keeps what a phone or a failed push says to one line of RelayErrorMaxLen bytes.
func ClipRelayError(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= RelayErrorMaxLen {
		return s
	}
	cut := RelayErrorMaxLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// RelayCollapseID hashes a collapse id so relays and distributors never see raw card or session ids.
func RelayCollapseID(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:16])
}
