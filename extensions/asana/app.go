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

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "asana"
const pageUI = "asana"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	now      func() time.Time
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	if a == nil {
		return nil, nil, nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

func (a *app) install(cli *client, hub *ext.Hub, receipts *writeStore) {
	if a == nil {
		return
	}
	if cli == nil {
		cli = newClient("", "")
	}
	if receipts == nil {
		receipts = newWriteStore("")
	}
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	a.mu.Lock()
	prev := a.client
	a.client = cli
	a.hub = notifier
	a.receipts = receipts
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.mu.Unlock()
	if prev != nil && prev != cli && prev.http != nil {
		prev.http.CloseIdleConnections()
	}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil {
		return nil, errors.New("Asana initialization parameters are missing")
	}
	clearState := func() {
		a.install(newClient("", ""), nil, newWriteStore(""))
	}
	if in == nil {
		clearState()
		return nil, errors.New("Asana initialization parameters are missing")
	}
	if len(bytes.TrimSpace(in.InitializeParams.Config)) > 0 {
		var cfg struct{}
		if err := decodeStrictJSONObject(in.InitializeParams.Config, &cfg, strictJSONOptions{
			allowUnknown:    true,
			exactStructKeys: true,
		}); err != nil {
			clearState()
			return nil, errors.New("invalid Asana configuration")
		}
	}
	token := strings.TrimSpace(in.Secrets["access_token"])
	if token == "" {
		store, err := openWriteStore(in.Info().DataDir)
		if err != nil {
			clearState()
			return nil, err
		}
		a.install(newClient("", ""), hub, store)
		return nil, nil
	}
	if err := validateToken(token); err != nil {
		clearState()
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		clearState()
		return nil, err
	}
	a.install(newClient(defaultAPIBase, token), hub, store)
	return nil, nil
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
	out := map[string]any{"state": "not_configured", "account": "Asana 我的任务"}
	if a == nil {
		return out
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.client == nil {
		return out
	}
	if a.client.tokenInvalid {
		out["state"] = "not_signed_in"
		out["error"] = errInvalidToken.Error()
		return out
	}
	if !a.client.configured() {
		return out
	}
	out["state"] = "ok"
	if a.lastErr != nil {
		out["error"] = clipText(sanitizeSingleLine(redactSensitiveText(a.lastErr.Error(), a.client.token)), 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		default:
			out["state"] = "error"
		}
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if a == nil {
		return nil, errors.New("Asana connector is unavailable")
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := decodeStrictJSONObject(raw, &in, strictJSONOptions{
			allowUnknown:    true,
			exactStructKeys: true,
		}); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return toolsResult{Tools: readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return textResult{Text: text}, nil
	case "actions.list":
		return toolsResult{Tools: actionTools}, nil
	case "actions.describe":
		c, _, _ := a.snapshot()
		token := ""
		if c != nil {
			token = c.token
		}
		return describeActionWithToken(in.Name, in.Args, token)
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

type manifestMeta struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

func parseManifestMeta(raw []byte) (manifestMeta, error) {
	var out manifestMeta
	if err := decodeStrictJSONObject(raw, &out, strictJSONOptions{
		allowUnknown:    true,
		exactStructKeys: true,
	}); err != nil {
		return manifestMeta{}, err
	}
	if out.ID != connectorID || strings.TrimSpace(out.Version) == "" {
		return manifestMeta{}, errors.New("embedded Asana manifest identity mismatch")
	}
	return out, nil
}

var about = func() manifestMeta {
	out, err := parseManifestMeta(manifest)
	if err != nil {
		panic(err)
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
