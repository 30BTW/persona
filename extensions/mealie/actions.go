package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "mealie_import_recipe" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in struct {
		URL string `json:"url"`
	}
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	clean, err := publicImportURL(in.URL)
	if err != nil {
		return nil, err
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": "Import a recipe into Mealie\nPublic webpage: " + clean}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, hub, receipts, gen := a.snapshot()
	if c == nil || receipts == nil {
		return nil, errors.New("Mealie is not initialized")
	}
	if c.base == "" || c.token == "" {
		return nil, errors.New("Mealie is not configured; set the instance URL and API token in extension settings")
	}
	if name != "mealie_import_recipe" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in struct {
		URL string `json:"url"`
	}
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	clean, err := publicImportURL(in.URL)
	if err != nil {
		return nil, err
	}
	keyData, _ := json.Marshal(map[string]string{"url": clean})
	key := string(keyData)

	fn := func() (string, error) {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		slug, err := c.importRecipe(writeCtx, clean)
		if err != nil {
			return "", err
		}
		// Bound the status update and page invalidation to the single successful
		// remote write; waiters and replays never run this closure.
		a.record(gen, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		return "Imported Mealie recipe: " + slug, nil
	}

	text, _, err := receipts.commitCtx(ctx, requestID, key, fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
