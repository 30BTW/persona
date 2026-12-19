package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// The settings RPC accepts arbitrary effort strings. Ask the very same server
// that will create the thread, including hidden models and subsequent pages.
func checkCodexSeedEffort(ctx context.Context, call codexAppCall, model, effort string) error {
	if model == "" || effort == "" {
		return nil
	}
	models, err := readCodexModels(ctx, func(_ context.Context, method string, params, result any) error {
		return call(method, params, result)
	})
	if err != nil {
		return fmt.Errorf("read Codex Desktop models: %w", err)
	}
	if !slices.Contains(models[model].levels, effort) {
		return fmt.Errorf("Codex Desktop model %q does not advertise reasoning effort %q", model, effort)
	}
	return nil
}

func updateCodexSeed(call codexAppCall, thread, model, effort string) error {
	settings := map[string]any{"threadId": thread}
	if model != "" {
		settings["model"] = model
	}
	if effort != "" {
		settings["effort"] = effort
	}
	return call("thread/settings/update", settings, nil)
}

// A failed readback alone never authorizes a second write. Only an unfinished
// seed may need to be loaded by a fresh app-server, before its first delivery.
func (n *Node) recoverCodexSeed(ctx context.Context, id, cli string, src codexSource, state sessionState) error {
	model, effort := state.DesktopPendingModel, state.DesktopPendingEffort
	if err := verifyCodexSeedSettings(ctx, src.home, src.thread, model, effort); err == nil || !state.DesktopSeedRetry {
		return err
	}
	if !rolloutUUID(src.thread) || state.Launcher != codexAppLauncher {
		return errors.New("invalid Codex Desktop seed")
	}
	err := withCodexAppServer(ctx, cli, src.home, state.Cwd, func(call codexAppCall) error {
		if err := checkCodexSeedEffort(ctx, call, model, effort); err != nil {
			return err
		}
		var queue struct {
			Data       []json.RawMessage
			NextCursor string
		}
		if err := call("thread/queue/list", map[string]any{"threadId": src.thread}, &queue); err != nil {
			return err
		}
		if queue.Data == nil || len(queue.Data) != 0 || queue.NextCursor != "" {
			return errors.New("cannot change settings on a queued Codex Desktop thread")
		}
		// A fresh server cannot update an unloaded thread. Check the identity
		// and empty history before and after loading it. Never start a turn.
		for _, method := range []string{"thread/read", "thread/resume"} {
			params := map[string]any{"threadId": src.thread}
			if method == "thread/read" {
				params["includeTurns"] = true
			}
			var result struct {
				Thread struct {
					ID, Originator string
					Turns          []json.RawMessage
				}
			}
			if err := call(method, params, &result); err != nil {
				return err
			}
			t := result.Thread
			if t.ID != src.thread || t.Originator != codexAppClient || t.Turns == nil || len(t.Turns) != 0 {
				return errors.New("cannot confirm an empty Persona-created Codex Desktop thread")
			}
		}
		return updateCodexSeed(call, src.thread, model, effort)
	})
	if err != nil {
		return err
	}
	// Even if SQLite is temporarily unavailable, the update was acknowledged.
	n.state.update(id, func(cur *sessionState) bool {
		if cur.DesktopPendingModel != model || cur.DesktopPendingEffort != effort {
			return false
		}
		cur.DesktopSeedRetry = false
		return true
	})
	return verifyCodexSeedSettings(ctx, src.home, src.thread, model, effort)
}
