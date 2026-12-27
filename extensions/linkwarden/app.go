package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "linkwarden"
const pageUI = "links"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

// toHubNotifier keeps the interface nil when the hub pointer is nil; assigning
// a typed-nil *ext.Hub directly would make a.hub != nil and panic on Invalidate.
func toHubNotifier(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

// snapshot publishes the current collaborators under the read lock so a request
// never reads a field while init replaces it.
func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

// swap installs the client and hub and closes the previous client's idle
// connections outside the lock. A nil store leaves the existing receipt store.
func (a *app) swap(next *client, hub *ext.Hub, store *writeStore) {
	a.mu.Lock()
	old := a.client
	a.client = next
	a.hub = toHubNotifier(hub)
	if store != nil {
		a.receipts = store
	}
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil {
		old.close()
	}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("Linkwarden initialization parameters are missing")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		// A rejected configuration must not leave the previous client reachable.
		a.swap(newClient("", ""), hub, nil)
		return nil, err
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	token := strings.TrimSpace(in.Secrets["api_key"])
	if token != "" {
		if err := validateAPIToken(token); err != nil {
			a.swap(newClient("", ""), hub, nil)
			return nil, err
		}
	}

	if rawURL == "" && token == "" {
		// Credentials removed: drop the old client so a stale token is not reused.
		a.swap(newClient("", ""), hub, newWriteStore(""))
		return nil, nil
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		// A rejected reconfiguration must not leave the previous credential reachable.
		a.swap(newClient("", ""), hub, nil)
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		a.swap(newClient("", ""), hub, nil)
		return nil, err
	}
	a.swap(newClient(base, token), hub, store)
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || !utf8.ValidString(trimmed) {
		return "", errors.New("Linkwarden instance URL must be a clean absolute address")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '\\' {
			return "", errors.New("Linkwarden instance URL contains unsupported characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("Linkwarden instance URL must be a clean absolute address")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return "", errors.New("Linkwarden requires HTTPS except on the local machine")
	}
	if host := u.Hostname(); host != "" {
		if ip := net.ParseIP(host); ip != nil {
			if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
				return "", errors.New("Linkwarden instance address is not reachable")
			}
		}
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return "", errors.New("Linkwarden instance port is invalid")
		}
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "" {
		u.Path = "/api/v1"
	} else if !strings.HasSuffix(u.Path, "/api/v1") {
		u.Path += "/api/v1"
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

const maxTokenBytes = 1024

// validateAPIToken rejects values that could inject headers or carry hidden
// formatting, including invalid UTF-8, internal whitespace/control bytes and
// bidirectional text controls. A trimmed empty token means "not configured".
func validateAPIToken(token string) error {
	if len(token) > maxTokenBytes || !utf8.ValidString(token) {
		return errors.New("Linkwarden API key contains unsupported characters")
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("Linkwarden API key contains unsupported characters")
		}
	}
	return nil
}

func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// record stores the result only when it belongs to the current client, so a
// call still in flight across credential rotation cannot overwrite new state.
func (a *app) record(c *client, err error) {
	if a == nil || c == nil || errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != c {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	token := ""
	if a.client == nil || a.client.token == "" {
		state = "not_configured"
	} else {
		token = a.client.token
	}
	out := map[string]any{"state": state, "account": "Linkwarden 自托管书签"}
	if a.lastErr != nil {
		// Redact again at the display boundary so no transport error can expose
		// proxy userinfo or the API secret regardless of how it was recorded.
		out["error"] = clipText(redactNetworkError(a.lastErr.Error(), token), 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	// The hub sends a single JSON null for parameter-less calls; only that exact
	// null is skipped. Additive fields from newer hubs are accepted.
	if err := decodeEnvelope(raw, &in); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		return describeAction(in.Name, in.Args)
	case "actions.do":
		if !validRequestID(in.RequestID) {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(ctx, in.RequestID, in.Name, in.Args)
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func main() {
	log.SetFlags(0)
	ext.Main(program(newApp()))
}

var about = func() (out struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
