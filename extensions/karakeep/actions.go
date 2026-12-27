package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

type saveArgs struct {
	URL string `json:"url"`
}

type updateArgs struct {
	ID         string  `json:"id"`
	Note       *string `json:"note"`
	Favourited *bool   `json:"favourited"`
	Archived   *bool   `json:"archived"`
}

type actionMeta struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type actionDescription struct {
	Action  actionMeta `json:"action"`
	Summary string     `json:"summary"`
}

// saveKeyPayload and updateKeyPayload keep fields in alphabetical JSON order so
// legacy plaintext receipts on disk match identically during rolling upgrades.
type saveKeyPayload struct {
	Action string `json:"action"`
	URL    string `json:"url"`
}

type updateKeyPayload struct {
	Action string      `json:"action"`
	ID     string      `json:"id"`
	Patch  updatePatch `json:"patch"`
}

func validNote(note string) error {
	if !utf8.ValidString(note) {
		return errors.New("note must be valid UTF-8")
	}
	if len([]rune(note)) > 10000 {
		return errors.New("note exceeds 10000 characters")
	}
	for _, r := range note {
		if hasUnsafeBodyChar(r) {
			return errors.New("note contains unsupported control characters")
		}
	}
	return nil
}

func (in updateArgs) patch() (updatePatch, error) {
	if err := validID(in.ID); err != nil {
		return updatePatch{}, err
	}
	var out updatePatch
	if in.Note != nil {
		if err := validNote(*in.Note); err != nil {
			return out, err
		}
		out.Note = in.Note
	}
	if in.Favourited != nil {
		out.Favourited = in.Favourited
	}
	if in.Archived != nil {
		out.Archived = in.Archived
	}
	if out.empty() {
		return out, errors.New("supply at least one field to update; omitted fields remain unchanged")
	}
	return out, nil
}

func validHTTPURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 8192 || !utf8.ValidString(trimmed) {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	for _, r := range trimmed {
		if hasUnsafeInlineChar(r) || unicode.IsSpace(r) {
			return "", errors.New("url contains unsupported control characters or whitespace")
		}
	}
	if strings.Contains(trimmed, `\`) {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	if port := u.Port(); port != "" && !validPortString(port) {
		return "", errors.New("url has an invalid port")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	host := strings.ToLower(u.Hostname())
	if host == "." || host == ".." || strings.Contains(host, "%") {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	u.Scheme = scheme
	u.Fragment = ""
	u.RawFragment = ""
	out := u.String()
	if len(out) > 8192 {
		return "", errors.New("url is too long")
	}
	return out, nil
}

func hashReceiptKey(payload any) (string, string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	legacyKey := string(raw)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), legacyKey, nil
}

func describeAction(name string, raw json.RawMessage) (actionDescription, error) {
	var summary string
	switch name {
	case "karakeep_save":
		var in saveArgs
		if err := decodeStrictObject(raw, maxArgsBytes, &in, "url"); err != nil {
			return actionDescription{}, err
		}
		u, err := validHTTPURL(in.URL)
		if err != nil {
			return actionDescription{}, err
		}
		summary = "Save to Karakeep: " + sanitizeSingleLine(u)
	case "karakeep_update":
		var in updateArgs
		if err := decodeStrictObject(raw, maxArgsBytes, &in, "id", "note", "favourited", "archived"); err != nil {
			return actionDescription{}, err
		}
		patch, err := in.patch()
		if err != nil {
			return actionDescription{}, err
		}
		data, err := json.Marshal(patch)
		if err != nil {
			return actionDescription{}, err
		}
		summary = "Update Karakeep bookmark " + sanitizeSingleLine(in.ID) + "\nOnly these fields: " + sanitizeSingleLine(string(data))
	default:
		return actionDescription{}, fmt.Errorf("unknown action %q", name)
	}
	return actionDescription{Action: actionMeta{Name: name, Visible: "owner"}, Summary: summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (connectorTextResponse, error) {
	if a == nil {
		return connectorTextResponse{}, errors.New("Karakeep extension is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(requestID); err != nil {
		return connectorTextResponse{}, err
	}
	c, hub, receipts := a.deps()
	if receipts == nil {
		return connectorTextResponse{}, errors.New("Karakeep write store is not initialized")
	}

	var key, legacyKey string
	var fn func(context.Context) (string, error)
	switch name {
	case "karakeep_save":
		var in saveArgs
		if err := decodeStrictObject(raw, maxArgsBytes, &in, "url"); err != nil {
			return connectorTextResponse{}, err
		}
		u, err := validHTTPURL(in.URL)
		if err != nil {
			return connectorTextResponse{}, err
		}
		key, legacyKey, err = hashReceiptKey(saveKeyPayload{Action: name, URL: u})
		if err != nil {
			return connectorTextResponse{}, err
		}
		fn = func(execCtx context.Context) (string, error) {
			item, err := c.save(execCtx, u)
			if err != nil {
				a.recordFor(c, err)
				return "", err
			}
			cleanID := sanitizeSingleLine(item.ID)
			if cleanID == "" {
				return "", errors.New("Karakeep returned no bookmark ID")
			}
			return "Saved to Karakeep: " + cleanID, nil
		}
	case "karakeep_update":
		var in updateArgs
		if err := decodeStrictObject(raw, maxArgsBytes, &in, "id", "note", "favourited", "archived"); err != nil {
			return connectorTextResponse{}, err
		}
		patch, err := in.patch()
		if err != nil {
			return connectorTextResponse{}, err
		}
		key, legacyKey, err = hashReceiptKey(updateKeyPayload{Action: name, ID: in.ID, Patch: patch})
		if err != nil {
			return connectorTextResponse{}, err
		}
		fn = func(execCtx context.Context) (string, error) {
			if err := c.update(execCtx, in.ID, patch); err != nil {
				a.recordFor(c, err)
				return "", err
			}
			return "Updated Karakeep bookmark " + in.ID, nil
		}
	default:
		return connectorTextResponse{}, fmt.Errorf("unknown action %q", name)
	}

	preflight := func() error {
		if c == nil || c.base == "" || c.token == "" {
			return errors.New("Karakeep API key is not configured")
		}
		if !validAPIKey(c.token) {
			a.recordFor(c, errToken)
			return errToken
		}
		return ctx.Err()
	}
	onCommitted := func() {
		a.recordFor(c, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
	}
	text, _, err := receipts.commitWithKeys(ctx, requestID, key, legacyKey, preflight, fn, onCommitted)
	if err != nil {
		return connectorTextResponse{}, err
	}
	return connectorTextResponse{Text: text}, nil
}
