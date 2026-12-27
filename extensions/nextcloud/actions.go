package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxNameBytes = 250

type createArgs struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

type actionMeta struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type actionDescription struct {
	Action  actionMeta `json:"action"`
	Summary string     `json:"summary"`
}

type actionResult struct {
	Text string `json:"text"`
}

func (in createArgs) validate() error {
	if !validRemotePath(in.Path) || !strings.HasSuffix(strings.ToLower(in.Path), ".md") || !utf8.ValidString(in.Text) || strings.TrimSpace(in.Text) == "" || len(in.Text) > 30000 {
		return errors.New("a new safe relative .md path and nonempty text of at most 30000 UTF-8 bytes are required")
	}
	// Nextcloud verifies every segment of a path it writes and refuses one longer than 250 bytes.
	for _, part := range strings.Split(in.Path, "/") {
		if len(part) > maxNameBytes {
			return errors.New("every file and folder name in the path must be at most 250 UTF-8 bytes")
		}
	}
	if strings.ContainsFunc(in.Text, func(r rune) bool {
		return (unicode.IsControl(r) && r != '\n' && r != '\t') || isBiDiControl(r)
	}) {
		return errors.New("note text contains unsupported control characters")
	}
	return nil
}

func hashNoteReceiptKey(name string, in createArgs) (string, string, error) {
	keyData, err := json.Marshal(in)
	if err != nil {
		return "", "", err
	}
	legacyKey := name + ":" + string(keyData)
	sum := sha256.Sum256([]byte(legacyKey))
	return name + ":sha256:" + hex.EncodeToString(sum[:]), legacyKey, nil
}

func describeAction(name string, raw json.RawMessage) (actionDescription, error) {
	if name != "nextcloud_create_note" {
		return actionDescription{}, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, "path", "text"); err != nil {
		return actionDescription{}, err
	}
	if err := in.validate(); err != nil {
		return actionDescription{}, err
	}
	return actionDescription{
		Action:  actionMeta{Name: name, Visible: "owner"},
		Summary: "Create a new Nextcloud Markdown note without overwriting\nPath: " + in.Path + "\n\n" + in.Text,
	}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (actionResult, error) {
	if err := validRequestID(requestID); err != nil {
		return actionResult{}, err
	}
	cl, hub, receipts := a.snapshot()
	if receipts == nil {
		return actionResult{}, errors.New("Nextcloud write store is not initialized")
	}
	if name != "nextcloud_create_note" {
		return actionResult{}, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, "path", "text"); err != nil {
		return actionResult{}, err
	}
	if err := in.validate(); err != nil {
		return actionResult{}, err
	}
	key, legacyKey, err := hashNoteReceiptKey(name, in)
	if err != nil {
		return actionResult{}, err
	}
	preflight := func() error {
		if cl == nil || cl.base == "" || cl.username == "" || cl.password == "" {
			return errors.New("Nextcloud instance URL, username and app password are required")
		}
		if !validUsername(cl.username) || !validPassword(cl.password) {
			a.record(errToken)
			return errToken
		}
		return nil
	}
	text, replayed, err := receipts.commitWithKeys(ctx, requestID, key, legacyKey, preflight, func() (string, error) {
		if err := cl.createNote(ctx, cl.username, in.Path, []byte(in.Text)); err != nil {
			a.record(err)
			return "", err
		}
		return "Created Nextcloud Markdown note: " + in.Path, nil
	})
	if err != nil {
		return actionResult{}, err
	}
	if !replayed {
		a.record(nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
	}
	return actionResult{Text: text}, nil
}
