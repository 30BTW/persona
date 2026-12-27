package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

type createArgs struct {
	BookID   int64  `json:"book_id"`
	Name     string `json:"name"`
	Markdown string `json:"markdown"`
}

type updateArgs struct {
	PageID   int64  `json:"page_id"`
	Name     string `json:"name,omitempty"`
	Markdown string `json:"markdown"`
}

// maxTitleChars and maxMarkdownChars bound page drafts across validation, tool schemas, and page state checks.
const (
	maxTitleChars    = 255
	maxMarkdownChars = 60000
)

func validTitle(value string) error {
	if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > maxTitleChars {
		return errors.New("page title must be nonempty and at most 255 characters")
	}
	if strings.ContainsFunc(value, isForbiddenSingleLineRune) {
		return errors.New("page title contains unsupported control characters")
	}
	return nil
}

func validMarkdown(value string) error {
	if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > maxMarkdownChars {
		return errors.New("Markdown must be nonempty and at most 60000 characters")
	}
	if strings.ContainsFunc(value, isForbiddenMarkdownRune) {
		return errors.New("Markdown contains unsupported control characters")
	}
	return nil
}

func (in createArgs) validate() error {
	if err := validID(in.BookID); err != nil {
		return err
	}
	if err := validTitle(in.Name); err != nil {
		return err
	}
	return validMarkdown(in.Markdown)
}

func (in updateArgs) validate() error {
	if err := validID(in.PageID); err != nil {
		return err
	}
	if in.Name != "" {
		if err := validTitle(in.Name); err != nil {
			return err
		}
	}
	return validMarkdown(in.Markdown)
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	var summary string
	switch name {
	case "bookstack_create_page":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("Create BookStack page in book %d\nTitle: %s\n\n%s", in.BookID, sanitizeSingleLine(in.Name), sanitizeMultiline(in.Markdown))
	case "bookstack_update_page":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		if in.Name != "" {
			summary = fmt.Sprintf("Replace Markdown source of BookStack page %d\nTitle: %s\n\n%s", in.PageID, sanitizeSingleLine(in.Name), sanitizeMultiline(in.Markdown))
		} else {
			summary = fmt.Sprintf("Replace Markdown source of BookStack page %d\n\n%s", in.PageID, sanitizeMultiline(in.Markdown))
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func receiptKeys(name string, keyArgs any) (string, string, error) {
	keyData, err := json.Marshal(keyArgs)
	if err != nil {
		return "", "", err
	}
	legacy := name + ":" + string(keyData)
	sum := sha256.Sum256([]byte(legacy))
	return name + ":sha256:" + hex.EncodeToString(sum[:]), legacy, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (textResult, error) {
	if a == nil {
		return textResult{}, errors.New("BookStack connector is unavailable")
	}
	if !validRequestID(requestID) {
		return textResult{}, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	c, hub, store := a.snapshot()
	if store == nil {
		return textResult{}, errors.New("BookStack write receipt store is unavailable")
	}

	var preflight func(context.Context) error
	var mutate func(context.Context) (string, error)
	var keyArgs any
	switch name {
	case "bookstack_create_page":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return textResult{}, err
		}
		if err := in.validate(); err != nil {
			return textResult{}, err
		}
		keyArgs = in
		preflight = func(callCtx context.Context) error {
			if err := c.configError(); err != nil {
				return err
			}
			_, err := c.book(callCtx, in.BookID)
			a.record(c, err)
			return err
		}
		mutate = func(callCtx context.Context) (string, error) {
			item, err := c.createPage(callCtx, in.BookID, in.Name, in.Markdown)
			a.record(c, err)
			if err != nil {
				return "", err
			}
			title := clipText(sanitizeSingleLine(item.Name), maxTitleChars)
			if title == "" {
				title = clipText(sanitizeSingleLine(in.Name), maxTitleChars)
			}
			return fmt.Sprintf("Created BookStack page #%d: %s", item.ID, title), nil
		}
	case "bookstack_update_page":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return textResult{}, err
		}
		if err := in.validate(); err != nil {
			return textResult{}, err
		}
		keyArgs = in
		preflight = func(callCtx context.Context) error {
			if err := c.configError(); err != nil {
				return err
			}
			item, err := c.page(callCtx, in.PageID)
			a.record(c, err)
			if err != nil {
				return err
			}
			if item.Markdown == "" {
				return errors.New("this page has no Markdown source; refusing to convert its HTML implicitly")
			}
			return nil
		}
		mutate = func(callCtx context.Context) (string, error) {
			if _, err := c.updatePage(callCtx, in.PageID, in.Name, in.Markdown); err != nil {
				a.record(c, err)
				return "", err
			}
			a.record(c, nil)
			return fmt.Sprintf("Updated BookStack page #%d", in.PageID), nil
		}
	default:
		return textResult{}, fmt.Errorf("unknown action %q", name)
	}
	canonicalKey, legacyKey, err := receiptKeys(name, keyArgs)
	if err != nil {
		return textResult{}, err
	}
	text, executed, err := store.commit(ctx, requestID, canonicalKey, legacyKey, preflight, mutate)
	if err != nil {
		return textResult{}, err
	}
	if executed && hub != nil {
		_ = hub.Invalidate(pageUI)
	}
	return textResult{Text: text}, nil
}
