package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type favoriteArgs struct {
	ItemID   string `json:"item_id"`
	Favorite *bool  `json:"favorite"`
}

func (in favoriteArgs) validate() error {
	if !validMediaID(in.ItemID) {
		return errors.New("item ID must be a Jellyfin media UUID")
	}
	if in.Favorite == nil {
		return errors.New("favorite is required")
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "jellyfin_set_favorite" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in favoriteArgs
	if err := decodeArgsObject(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": fmt.Sprintf("Update Jellyfin item %s\nFavorite: %v", in.ItemID, *in.Favorite)}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validRequestID(requestID) {
		return nil, errInvalidRequestID
	}
	if name != "jellyfin_set_favorite" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	c, hub, receipts := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return nil, errNotConfigured
	}
	if receipts == nil {
		return nil, errStoreUnavailable
	}
	var in favoriteArgs
	if err := decodeArgsObject(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	fav := *in.Favorite
	keyData, _ := json.Marshal(in)
	key := name + ":" + string(keyData)

	// Success effects are bound to the first real remote write itself, which
	// runs detached from the leader's wait. They execute exactly once (the
	// closure runs once); waiters and done-cache replays never reach it. The
	// store mutex is not held here.
	fn := func(writeCtx context.Context) (string, error) {
		me, err := c.currentUser(writeCtx)
		if err != nil {
			// Read-only precondition: the favorite write has not happened, so
			// the store may drop the pending receipt and allow a retry.
			return "", markPreWrite(err)
		}
		if err := c.favorite(writeCtx, me.ID, in.ItemID, fav); err != nil {
			return "", err
		}
		a.record(c, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		return fmt.Sprintf("Updated Jellyfin item %s; favorite: %v", in.ItemID, fav), nil
	}

	text, _, err := receipts.commitCtx(ctx, requestID, key, fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
