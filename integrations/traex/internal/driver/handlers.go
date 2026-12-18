package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// requestParams is the subset of session.start the plugin consumes.
type startParams struct {
	SessionID      string `json:"session_id"`
	CWD            string `json:"cwd"`
	Prompt         string `json:"prompt"`
	Text           string `json:"text"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	PermissionMode string `json:"permission_mode"`
	Resume         string `json:"resume"`
}

type interruptParams struct {
	SessionID   string `json:"session_id"`
	Interactive bool   `json:"interactive"`
}

type closeParams struct {
	SessionID string `json:"session_id"`
}

type itemsParams struct {
	SessionID string `json:"session_id"`
	AfterSeq  int64  `json:"after_seq"`
	Limit     int    `json:"limit"`
}

type historyParams struct {
	Since  string `json:"since"`
	Until  string `json:"until"`
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor"`
}

// handlers registers the additional node→runtime methods the SDK Client does
// not model natively (session.start/interrupt/close are handled via OnSend
// only for send; start/interrupt/close arrive as generic Handlers).
func (d *Driver) handlers() map[string]runtimesdk.RequestHandler {
	return map[string]runtimesdk.RequestHandler{
		runtimesdk.MethodSessionStart:     d.handleStart,
		runtimesdk.MethodSessionInterrupt: d.handleInterrupt,
		runtimesdk.MethodSessionClose:     d.handleClose,
		runtimesdk.MethodSessionItems:     d.handleItems,
		runtimesdk.MethodSessionsHistory:  d.handleHistory,
		"session.history":                 d.handleHistory,
		"session.list":                    d.handleSessionList,
		"session.read":                    d.handleSessionRead,
	}
}

// startResult is the session.start reply envelope the node decodes:
// {"session": {SessionRow}}.
type startResult struct {
	Session runtimesdk.SessionRow `json:"session"`
}

func (d *Driver) handleStart(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p startParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	if p.CWD == "" {
		p.CWD = d.home
	}

	app, err := d.ensureApp(ctx)
	if err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}

	var threadID string
	if p.Resume != "" {
		res, err := app.Client().ResumeThread(ctx, appserver.ThreadResumeParams{ThreadID: p.Resume})
		if err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, "resume thread: "+err.Error(), nil)
		}
		threadID = res.Thread.ID
	} else {
		res, err := app.Client().StartThread(ctx, appserver.ThreadStartParams{
			Cwd:            p.CWD,
			Model:          p.Model,
			Effort:         p.Effort,
			ApprovalPolicy: approvalPolicy(p.PermissionMode),
		})
		if err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, "thread/start: "+err.Error(), nil)
		}
		threadID = res.Thread.ID
	}

	sid := p.SessionID
	if sid == "" {
		sid = threadID
	}
	d.mu.Lock()
	d.sessions[sid] = &sessionState{ID: sid, AppThread: threadID, CWD: p.CWD, Model: p.Model}
	d.mu.Unlock()

	row := runtimesdk.SessionRow{
		SessionID:        sid,
		CWD:              p.CWD,
		Status:           "working",
		Agent:            "traex",
		AgentLabel:       "TRAE CLI",
		Model:            p.Model,
		StartedAt:        time.Now().UTC().Format(time.RFC3339Nano),
		Launcher:         "traex",
		Starting:         false,
		StartedByPersona: true,
	}

	// A first message rides with start (the node's prompt field). Send it as
	// the first turn; the app-server event handler streams deltas.
	first := p.Prompt
	if first == "" {
		first = p.Text
	}
	if first != "" {
		if err := d.startTurn(ctx, sid, threadID, first, p.Model, p.Effort); err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
		}
	}

	// The list snapshot now includes the new session.
	_ = d.PushSnapshot(context.Background())
	return startResult{Session: row}, nil
}

func approvalPolicy(mode string) string {
	switch mode {
	case "bypassPermissions":
		return "never"
	case "plan":
		return "on-request"
	default:
		return "untrusted"
	}
}

// handleSend implements session.send / session.send_unseen. The SDK deduplicates
// by client_msg_id before invoking this.
func (d *Driver) handleSend(ctx context.Context, req runtimesdk.SendRequest) (runtimesdk.SendResult, error) {
	d.mu.Lock()
	st, ok := d.sessions[req.SessionID]
	d.mu.Unlock()
	if !ok {
		// A send may target a discovered on-disk session: attach it lazily via
		// resume so the message continues the Codex thread.
		app, err := d.ensureApp(ctx)
		if err != nil {
			return runtimesdk.SendResult{}, err
		}
		res, err := app.Client().ResumeThread(ctx, appserver.ThreadResumeParams{ThreadID: req.SessionID})
		if err != nil {
			return runtimesdk.SendResult{}, runtimesdk.NewRPCError(runtimesdk.ErrCodeNotConnected,
				"session not resumable: "+err.Error(), nil)
		}
		st = &sessionState{ID: req.SessionID, AppThread: res.Thread.ID}
		d.mu.Lock()
		d.sessions[req.SessionID] = st
		d.mu.Unlock()
	}
	if err := d.startTurn(ctx, req.SessionID, st.AppThread, req.Text, req.Model, string(req.Effort)); err != nil {
		return runtimesdk.SendResult{}, err
	}
	return runtimesdk.SendResult{OK: true}, nil
}

func (d *Driver) startTurn(ctx context.Context, sid, threadID, text, model, effort string) error {
	app, err := d.ensureApp(ctx)
	if err != nil {
		return err
	}
	res, err := app.Client().StartTurn(ctx, appserver.TurnStartParams{
		ThreadID: threadID,
		Input:    []appserver.InputItem{appserver.TextInput(text)},
		Model:    model,
		Effort:   effort,
	})
	if err != nil {
		return fmt.Errorf("turn/start: %w", err)
	}
	d.mu.Lock()
	if st := d.sessions[sid]; st != nil {
		st.turnID = res.Turn.ID
	}
	d.mu.Unlock()
	return nil
}

func (d *Driver) handleInterrupt(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p interruptParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	d.mu.Lock()
	st := d.sessions[p.SessionID]
	d.mu.Unlock()
	if st == nil {
		return map[string]any{"ok": true, "settled": true}, nil
	}
	app, err := d.ensureApp(ctx)
	if err != nil {
		return nil, err
	}
	if err := app.Client().InterruptTurn(ctx, st.AppThread, st.turnID); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}
	return map[string]any{"ok": true, "settled": true}, nil
}

func (d *Driver) handleClose(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p closeParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	d.mu.Lock()
	st := d.sessions[p.SessionID]
	delete(d.sessions, p.SessionID)
	d.mu.Unlock()
	if st != nil {
		if app := d.currentApp(); app != nil {
			_ = app.Client().Notify(appserver.MethodThreadClose, map[string]any{"threadId": st.AppThread})
		}
	}
	return map[string]any{"ok": true, "closed": true}, nil
}

// handleItems answers session.items with a read of the rollout transcript.
func (d *Driver) handleItems(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p itemsParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	items, toSeq, err := d.store.ReadItems(p.SessionID, traexstore.ReadOptions{AfterSeq: p.AfterSeq, Limit: p.Limit})
	if err != nil {
		if errors.Is(err, traexstore.ErrSessionNotFound) {
			return nil, runtimesdk.NewRPCError("not_found", "session not found", nil)
		}
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}
	return map[string]any{
		"items":      items,
		"to_seq":     toSeq,
		"has_more":   false,
		"more_after": false,
	}, nil
}

// handleSessionList is the explicit session.list extension method required by
// the slice: it returns the current snapshot rows.
func (d *Driver) handleSessionList(_ context.Context, _ string, _ json.RawMessage) (any, error) {
	rows, err := d.store.Rows()
	if err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}
	return map[string]any{"sessions": rows}, nil
}

// handleSessionRead is the explicit session.read extension method: it returns
// the full item page for one session.
func (d *Driver) handleSessionRead(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	return d.handleItems(ctx, "session.read", raw)
}

// handleHistory answers sessions.history within a time window. The plugin
// scans its home; the window filters by UpdatedAt and the page is capped.
func (d *Driver) handleHistory(_ context.Context, _ string, raw json.RawMessage) (any, error) {
	var p historyParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	since, err := time.Parse(time.RFC3339Nano, p.Since)
	if err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, "since must be RFC3339", nil)
	}
	until := time.Now().UTC()
	if p.Until != "" {
		if until, err = time.Parse(time.RFC3339Nano, p.Until); err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, "until must be RFC3339", nil)
		}
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	sessions, err := d.store.Scan()
	if err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}
	rows := make([]any, 0, limit)
	for _, s := range sessions {
		if s.UpdatedAt.Before(since) || !s.UpdatedAt.Before(until) {
			continue
		}
		row := runtimesdk.SessionRow{
			SessionID:  s.ID,
			Title:      s.Title,
			CWD:        s.CWD,
			Status:     "offline",
			Agent:      "traex",
			AgentLabel: "TRAE CLI",
			Model:      s.Model,
			UpdatedAt:  s.UpdatedAt.UTC().Format(time.RFC3339Nano),
			LastText:   s.LastText,
			Rev:        s.Size,
			Launcher:   "traex",
		}
		rows = append(rows, row)
		if len(rows) >= limit {
			break
		}
	}
	return map[string]any{
		"rows":        rows,
		"next_cursor": "",
		"complete":    true,
	}, nil
}

// handleHealth answers driver.health with the probed CLI state.
func (d *Driver) handleHealth(ctx context.Context, req runtimesdk.DriverHealthRequest) (runtimesdk.DriverHealthResult, error) {
	version, err := d.probeVersion(ctx)
	if err != nil {
		return runtimesdk.DriverHealthResult{OK: false, Error: err.Error(), Code: "cli_unavailable"}, nil
	}
	return runtimesdk.DriverHealthResult{OK: true, Version: version}, nil
}

// handleModels reports the known TRAE model catalog. The external plugin
// ships the Codex-family defaults; live discovery is a future extension.
func (d *Driver) handleModels(_ context.Context, _ runtimesdk.DriverModelsRequest) (runtimesdk.DriverModelsResult, error) {
	models := []runtimesdk.DriverModelInfo{
		{ID: "gpt-5", Name: "GPT-5", DefaultEffort: runtimesdk.DriverEffortMedium,
			Efforts: []runtimesdk.DriverEffortLevel{
				runtimesdk.DriverEffortMinimal, runtimesdk.DriverEffortLow, runtimesdk.DriverEffortMedium,
				runtimesdk.DriverEffortHigh, runtimesdk.DriverEffortXHigh, runtimesdk.DriverEffortMax,
			}},
	}
	return runtimesdk.DriverModelsResult{Models: models, DefaultModel: "gpt-5"}, nil
}
