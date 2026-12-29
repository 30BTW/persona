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
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	connectorID = "todoist"
	pageUI      = "todoist"
)

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	context  contextData
	at       time.Time
	timezone string
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app {
	return &app{client: newClient(apiBase, ""), receipts: newWriteStore("")}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil {
		return nil, errors.New("missing Todoist initialization parameters")
	}
	if in == nil {
		err := errors.New("missing Todoist initialization parameters")
		a.reset(err)
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		a.reset(err)
		return nil, err
	}
	next := newClient(apiBase, in.Secrets["api_token"])
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	a.mu.Lock()
	prev := a.client
	a.client, a.receipts, a.hub = next, store, notifier
	a.context, a.at = contextData{}, time.Time{}
	a.lastOK, a.lastErr = time.Time{}, next.err
	a.timezone = strings.TrimSpace(in.Hub.Timezone)
	a.mu.Unlock()
	closeClientIdle(prev, next)
	return nil, nil
}

func (a *app) reset(err error) {
	next := newClient(apiBase, "")
	a.mu.Lock()
	prev := a.client
	a.client, a.receipts, a.hub = next, nil, nil
	a.context, a.at = contextData{}, time.Time{}
	a.lastOK, a.lastErr = time.Time{}, err
	a.timezone = ""
	a.mu.Unlock()
	closeClientIdle(prev, next)
}

func closeClientIdle(prev, next *client) {
	if prev != nil && prev != next && prev.http != nil {
		prev.http.CloseIdleConnections()
	}
}

func (a *app) api() *client {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client
}

func (a *app) store() *writeStore {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.receipts
}

func (a *app) tz() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.timezone
}

func (a *app) invalidate() {
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	if hub != nil {
		_ = hub.Invalidate(pageUI)
	}
}

func (a *app) record(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recordLocked(a.client, err)
}

func (a *app) recordFor(c *client, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recordLocked(c, err)
}

func (a *app) recordLocked(c *client, err error) {
	if a.client != c {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else if !requestOnly(err) && !errors.Is(err, context.Canceled) {
		a.lastErr = err
	}
}

func requestOnly(err error) bool {
	return errors.Is(err, errNotFound) || errors.Is(err, errBadRequest)
}

type scrubbedError struct {
	msg string
	err error
}

func (e scrubbedError) Error() string { return e.msg }
func (e scrubbedError) Unwrap() error { return e.err }

func (a *app) scrubFor(c *client, err error) error {
	if err == nil {
		return nil
	}
	orig := err.Error()
	text := redactURLUserinfo(orig)
	if c != nil {
		text = c.redact(text)
	}
	if cur := a.api(); cur != nil && cur != c {
		text = cur.redact(text)
	}
	if text == orig {
		return err
	}
	return scrubbedError{msg: text, err: err}
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	if a.client == nil || a.client.token == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Todoist 个人任务"}
	lastErr := a.lastErr
	if lastErr == nil && a.client != nil {
		lastErr = a.client.err
	}
	if lastErr != nil {
		out["error"] = clipText(a.client.redact(lastErr.Error()), 200)
		switch {
		case errors.Is(lastErr, errToken), errors.Is(lastErr, errBadToken):
			out["state"] = "not_signed_in"
		case errors.Is(lastErr, errRateLimited):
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
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := decodeStrictEnvelope(raw, &in, maxRPCParamBytes); err != nil {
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
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		r := &ext.UIRequest{UIParams: wire.UIParams{TZ: a.tz()}}
		text, err := a.callTool(ctx, r, in.Name, in.Args)
		if err != nil {
			return nil, a.scrubFor(nil, err)
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		out, err := a.describe(in.Name, in.Args)
		return out, a.scrubFor(nil, err)
	case "actions.do":
		if !validReceiptID(in.RequestID) {
			return nil, errInvalidReceiptID
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := a.doAction(ctx, in.RequestID, in.Name, in.Args)
		return out, a.scrubFor(nil, err)
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func (a *app) contextRead(ctx context.Context) (contextData, error) {
	a.mu.RLock()
	c, ctxData, at := a.client, a.context, a.at
	a.mu.RUnlock()
	if !at.IsZero() && time.Since(at) < 2*time.Minute {
		return ctxData, nil
	}
	read, err := c.context(ctx)
	a.recordFor(c, err)
	if err != nil {
		return contextData{}, err
	}
	a.mu.Lock()
	if a.client == c {
		a.context, a.at = read, time.Now()
	}
	a.mu.Unlock()
	return read, nil
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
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
