package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "immich"
const pageUI = "library"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app {
	return &app{client: newClient("", ""), receipts: newWriteStore("")}
}

func toHubNotifier(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

// install atomically swaps the runtime state and closes the previous client's
// idle connections so removed or replaced credentials cannot linger.
func (a *app) install(next *client, hub *ext.Hub, store *writeStore) {
	a.mu.Lock()
	old := a.client
	a.client = next
	a.hub = toHubNotifier(hub)
	if store != nil {
		a.receipts = store
	}
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil {
		return nil, errors.New("missing application state")
	}
	if in == nil {
		a.install(newClient("", ""), hub, newWriteStore(""))
		return nil, errors.New("missing initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if rawCfg := bytes.TrimSpace(in.InitializeParams.Config); len(rawCfg) > 0 && !bytes.Equal(rawCfg, []byte("null")) {
		if err := validateSingleObject(rawCfg, maxConfigBytes); err != nil {
			a.install(newClient("", ""), hub, newWriteStore(""))
			return nil, errors.New("invalid Immich configuration JSON")
		}
	}
	if err := in.Config(&cfg); err != nil {
		a.install(newClient("", ""), hub, newWriteStore(""))
		return nil, err
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	token := strings.TrimSpace(in.Secrets["api_token"])
	if !validAPIToken(token) {
		// A malformed secret must not leave the previous client and credentials reachable.
		a.install(newClient("", ""), hub, newWriteStore(""))
		return nil, errors.New("Immich API key contains unsupported whitespace or control characters")
	}
	if rawURL == "" {
		// No instance means the extension is disabled; drop any previous client.
		a.install(newClient("", ""), hub, newWriteStore(""))
		return nil, nil
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		// A rejected half-configuration must not leave the previous credentials usable.
		a.install(newClient("", ""), hub, newWriteStore(""))
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		a.install(newClient("", ""), hub, newWriteStore(""))
		return nil, err
	}
	a.install(newClient(base, token), hub, store)
	return nil, nil
}

// validAPIToken accepts an empty token (unconfigured) and otherwise rejects
// invalid UTF-8, internal whitespace, control characters, and BiDi controls.
func validAPIToken(token string) bool {
	if token == "" {
		return true
	}
	if !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) {
			return false
		}
	}
	return true
}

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
	var token string
	var configured bool
	var lastOK time.Time
	var lastErr error
	if a.client != nil {
		token = a.client.token
		configured = a.client.configured()
	}
	lastOK, lastErr = a.lastOK, a.lastErr
	a.mu.RUnlock()

	state := "ok"
	if !configured || token == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Immich 照片库"}
	if lastErr != nil {
		out["error"] = clipText(redactSecrets(lastErr.Error(), token), 200)
		switch {
		case errors.Is(lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	}
	if !lastOK.IsZero() {
		out["last_sync"] = lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(raw) > maxConnectorParamBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	if err := decodeConnectorObject(raw, &in); err != nil {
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
		if err := validRequestID(in.RequestID); err != nil {
			return nil, err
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
	if out.ID == "" || out.Version == "" {
		panic("invalid embedded extension manifest: missing id or version")
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
