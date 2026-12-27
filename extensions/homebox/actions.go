package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"
)

type createArgs struct {
	EntityTypeID string   `json:"entity_type_id"`
	LocationID   string   `json:"location_id"`
	Name         string   `json:"name"`
	Description  string   `json:"description,omitempty"`
	Quantity     float64  `json:"quantity"`
	TagIDs       []string `json:"tag_ids,omitempty"`
}

// maxDescriptionChars is the longest item description: the validation, the tool schema and the page state check use it.
const maxDescriptionChars = 1000

// maxNameChars is the longest item name: the validation, the tool schema and the page state check use it.
const maxNameChars = 255

func (in createArgs) validate() error {
	if !validEntityID(in.EntityTypeID) || !validEntityID(in.LocationID) || strings.TrimSpace(in.Name) == "" || len([]rune(in.Name)) > maxNameChars || len([]rune(in.Description)) > maxDescriptionChars || math.IsNaN(in.Quantity) || math.IsInf(in.Quantity, 0) || in.Quantity <= 0 || in.Quantity > 1000000 || len(in.TagIDs) > 20 {
		return errors.New("valid type/location UUIDs, a bounded name/description, positive quantity and at most 20 tags are required")
	}
	if strings.ContainsFunc(in.Name, func(r rune) bool {
		return unicode.IsControl(r) || isBidiControl(r)
	}) || strings.ContainsFunc(in.Description, func(r rune) bool {
		if isBidiControl(r) {
			return true
		}
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) {
		return errors.New("item text contains unsupported control characters")
	}
	seen := map[string]bool{}
	for _, id := range in.TagIDs {
		if !validEntityID(id) || seen[id] {
			return errors.New("tag IDs must be unique UUIDs returned by Homebox")
		}
		seen[id] = true
	}
	return nil
}

func decodeCreateArgs(raw json.RawMessage) (createArgs, error) {
	var in createArgs
	if err := decodeArgsObject(raw, &in); err != nil {
		return createArgs{}, err
	}
	return in, nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "homebox_create_item" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	in, err := decodeCreateArgs(raw)
	if err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("Create Homebox item\nType: %s\nParent location: %s\nName: %s\nQuantity: %g", in.EntityTypeID, in.LocationID, in.Name, in.Quantity)
	if in.Description != "" {
		summary += "\nDescription: " + in.Description
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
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
	if name != "homebox_create_item" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	c, hub, receipts := a.snapshot()
	if c == nil || c.base == "" || c.token == "" {
		return nil, errNotConfigured
	}
	if receipts == nil {
		// Do not silently fall back to an ephemeral map: it would discard the
		// request-id idempotency and single-flight guarantees.
		return nil, errStoreUnavailable
	}
	in, err := decodeCreateArgs(raw)
	if err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	keyData, _ := json.Marshal(in)
	key := name + ":" + string(keyData)

	// The success effects are bound to the first real remote write itself, which
	// runs detached from the leader's wait. They execute exactly once (the
	// closure runs once); waiters and done-cache replays never reach it. The
	// store mutex is not held here.
	fn := func(writeCtx context.Context) (string, error) {
		item, err := c.createItem(writeCtx, in.EntityTypeID, in.LocationID, in.Name, in.Description, in.Quantity, in.TagIDs)
		if err != nil {
			return "", err
		}
		a.record(c, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		if validEntityID(item.ID) {
			return "Created Homebox item " + item.ID + ": " + item.Name, nil
		}
		return "Created Homebox item", nil
	}

	text, _, err := receipts.commitCtx(ctx, requestID, key, fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
