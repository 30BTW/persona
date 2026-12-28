package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// saveOnce persists the request before contacting Raindrop. A timeout is an unknown result, not permission to retry.
func (a *app) saveOnce(ctx context.Context, requestID string, raw json.RawMessage) (raindrop, error) {
	if !validRequestID(requestID) {
		return raindrop{}, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	var args saveArgs
	if err := decodeArgs(raw, &args); err != nil {
		return raindrop{}, err
	}
	if err := a.resolveSaveCollection(&args); err != nil {
		return raindrop{}, err
	}
	if err := normalizeSave(&args); err != nil {
		return raindrop{}, err
	}
	key, err := json.Marshal(args)
	if err != nil {
		return raindrop{}, err
	}
	c, hub, store := a.snapshot()
	if c == nil || strings.TrimSpace(c.token) == "" {
		return raindrop{}, errMissingToken
	}
	if store == nil {
		return raindrop{}, errors.New("save receipt store is unavailable")
	}
	item, err := store.commit(ctx, requestID, string(key), func(callCtx context.Context) (raindrop, error) {
		saved, err := c.save(callCtx, args)
		a.record(c, err)
		if err != nil {
			return raindrop{}, err
		}
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		return saved, nil
	})
	if err != nil {
		return raindrop{}, err
	}
	return item, nil
}

func (a *app) saveFromPage(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.ActionResult, error) {
	args := st.Save
	if err := normalizeSave(&args); err != nil {
		return nil, err
	}
	if st.DraftID == "" {
		return nil, errors.New("the save form has expired; reopen it before saving")
	}
	raw, _ := json.Marshal(args)
	item, err := a.saveOnce(ctx, "ui:"+st.DraftID, raw)
	if err != nil {
		return nil, err
	}
	cols, _ := a.listCollections(ctx)
	return &wire.ActionResult{Toast: fmt.Sprintf(textsFor(r.Locale).savedHere, collectionLabel(item, cols, textsFor(r.Locale))), Pop: true}, nil
}

func splitTags(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == '\n' })
}
