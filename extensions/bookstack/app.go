package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "bookstack"
const pageUI = "bookstack"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

type textResult struct {
	Text string `json:"text"`
}

type toolsResult struct {
	Tools []tool `json:"tools"`
}

func newApp() *app { return &app{client: newClient("", "", ""), receipts: newWriteStore("")} }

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
		cli = newClient("", "", "")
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
		return nil, errors.New("BookStack initialization parameters are missing")
	}
	clearState := func() {
		a.install(newClient("", "", ""), nil, newWriteStore(""))
	}
	if in == nil {
		clearState()
		return nil, errors.New("BookStack initialization parameters are missing")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if len(bytes.TrimSpace(in.InitializeParams.Config)) > 0 {
		if err := decodeStrictJSONObject(in.InitializeParams.Config, &cfg, strictJSONOptions{
			allowUnknown:    true,
			exactStructKeys: true,
		}); err != nil {
			clearState()
			return nil, errors.New("invalid BookStack configuration")
		}
	}
	tokenID := strings.TrimSpace(in.Secrets["token_id"])
	tokenSecret := strings.TrimSpace(in.Secrets["token_secret"])

	if strings.TrimSpace(cfg.InstanceURL) == "" && tokenID == "" && tokenSecret == "" {
		store, err := openWriteStore(in.Info().DataDir)
		if err != nil {
			clearState()
			return nil, err
		}
		a.install(newClient("", "", ""), hub, store)
		return nil, nil
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		clearState()
		return nil, err
	}
	if tokenID != "" {
		if err := validateTokenPart(tokenID); err != nil {
			clearState()
			return nil, err
		}
	}
	if tokenSecret != "" {
		if err := validateTokenPart(tokenSecret); err != nil {
			clearState()
			return nil, err
		}
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		clearState()
		return nil, err
	}
	a.install(newClient(base, tokenID, tokenSecret), hub, store)
	return nil, nil
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func hasUnsafeURLPath(u *url.URL) bool {
	if strings.Contains(u.Path, "//") || strings.Contains(u.RawPath, "//") {
		return true
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	if u.RawPath != "" {
		lower := strings.ToLower(u.RawPath)
		if strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
			return true
		}
	}
	return false
}

func instanceURL(raw string) (string, error) {
	if strings.ContainsFunc(raw, isForbiddenSingleLineRune) {
		return "", errors.New("BookStack instance URL must be a clean absolute address")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "?#\\") {
		return "", errors.New("BookStack instance URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" ||
		strings.HasSuffix(u.Host, ":") || !validPortString(u.Port()) || hasUnsafeURLPath(u) {
		return "", errors.New("BookStack instance URL must be a clean absolute address")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && isLoopbackHost(u.Hostname())) {
		return "", errors.New("BookStack requires HTTPS except on the local machine")
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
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
	out := map[string]any{"state": "not_configured", "account": "BookStack 知识库"}
	if a == nil {
		return out
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.client == nil || !a.client.configured() {
		return out
	}
	out["state"] = "ok"
	if a.lastErr != nil {
		out["error"] = clipText(redactSecrets(sanitizeSingleLine(a.lastErr.Error()), a.client.tokenID, a.client.tokenSecret), 200)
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
		return nil, errors.New("BookStack connector is unavailable")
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
		return manifestMeta{}, errors.New("embedded BookStack manifest identity mismatch")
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
