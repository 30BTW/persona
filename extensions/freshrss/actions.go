package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type readArgs struct {
	ItemID string `json:"item_id"`
}

func (in readArgs) validate() error {
	if !validItemID(in.ItemID) {
		return errors.New("item ID must be an exact reader item ID returned by FreshRSS")
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "freshrss_mark_read" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in readArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": "Mark FreshRSS article as read\nItem: " + in.ItemID}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if name != "freshrss_mark_read" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in readArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	keyData, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	c, hub, store := a.snapshot()
	if c == nil || store == nil {
		return nil, errors.New("FreshRSS write dependencies are unavailable")
	}
	// The write is shared by every waiter on this request id. Detach it from the
	// leader's request cancellation so one caller going away cannot abort the
	// remote write and leave the receipt pending for everyone else; keep a
	// bounded deadline so a stalled write still terminates. The context lives
	// inside the write closure, which finishes after the shared remote call.
	text, err := store.commitContext(ctx, requestID, string(keyData), func() (string, error) {
		writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancelWrite()
		if err := c.markRead(writeCtx, in.ItemID); err != nil {
			return "", err
		}
		return "Marked FreshRSS article as read", nil
	})
	if err != nil {
		return nil, err
	}
	a.recordFor(c, nil)
	if hub != nil {
		_ = hub.Invalidate(pageUI)
	}
	return map[string]any{"text": text}, nil
}
