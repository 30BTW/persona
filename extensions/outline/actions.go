package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const detachedWriteTimeout = 30 * time.Second

type createArgs struct {
	CollectionID string `json:"collection_id"`
	Title        string `json:"title"`
	Text         string `json:"text"`
}

func (in createArgs) validate() error {
	if in.CollectionID != "personal" && !uuidPattern.MatchString(in.CollectionID) {
		return errors.New("collection must be a UUID returned by outline_collections or personal")
	}
	if strings.TrimSpace(in.Title) == "" || len([]rune(in.Title)) > 100 || strings.ContainsFunc(in.Title, isForbiddenSingleLineRune) {
		return errors.New("title must be nonempty, at most 100 characters and without control characters")
	}
	if strings.TrimSpace(in.Text) == "" || len([]rune(in.Text)) > 100000 || strings.ContainsFunc(in.Text, isForbiddenBodyControl) {
		return errors.New("document text must be nonempty, at most 100000 characters and without unsupported control characters")
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "outline_create_document" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	summary := "Create unpublished Outline document\nCollection: " + in.CollectionID + "\nTitle: " + sanitizeSingleLine(in.Title) + "\nPublish: false\n\n" + sanitizeMultiline(in.Text)
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func receiptKeys(name string, in createArgs) (string, string, error) {
	keyData, err := json.Marshal(in)
	if err != nil {
		return "", "", err
	}
	legacy := name + ":" + string(keyData)
	sum := sha256.Sum256([]byte(legacy))
	return "sha256:" + hex.EncodeToString(sum[:]), legacy, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if name != "outline_create_document" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	if !validRequestID(requestID) {
		return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	var in createArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	c, hub, store := a.snapshot()
	if c == nil {
		return nil, errors.New("Outline API key is not configured")
	}
	if c.tokenInvalid {
		return nil, errInvalidToken
	}
	if c.base == "" || c.token == "" {
		return nil, errors.New("Outline API key is not configured")
	}
	if store == nil {
		return nil, errors.New("Outline write receipt store is unavailable")
	}
	canonicalKey, legacyKey, err := receiptKeys(name, in)
	if err != nil {
		return nil, err
	}
	text, err := store.commit(ctx, requestID, canonicalKey, legacyKey, func() (string, error) {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedWriteTimeout)
		defer cancel()
		item, err := c.create(writeCtx, in.CollectionID, in.Title, in.Text)
		a.record(c, err)
		if err != nil {
			return "", err
		}
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		id := clipText(sanitizeSingleLine(item.ID), 128)
		title := clipText(sanitizeSingleLine(item.Title), 200)
		return "Created unpublished Outline document " + id + ": " + title, nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
