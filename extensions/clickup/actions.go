package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type createArgs struct {
	ListID      string `json:"list_id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type statusArgs struct {
	TaskID string `json:"task_id"`
	Status string `json:"status"`
}

// The longest task name, description, and status across validation, tool schemas, and page state checks.
const (
	maxNameChars        = 500
	maxDescriptionChars = 30000
	maxStatusChars      = 100
)

func validText(value string, limit int, multiline bool) error {
	if !utf8.ValidString(value) {
		return errors.New("task text must be valid UTF-8")
	}
	if len([]rune(value)) > limit {
		return errors.New("task text exceeds the extension limit")
	}
	for _, r := range value {
		if isUnsafeDisplayRune(r) || unicode.IsControl(r) && (!multiline || r != '\n' && r != '\t') {
			return errors.New("task text contains unsupported control characters")
		}
	}
	return nil
}

func (in createArgs) validate() error {
	if err := validID(in.ListID); err != nil {
		return err
	}
	if strings.TrimSpace(in.Name) == "" || validText(in.Name, maxNameChars, false) != nil || validText(in.Description, maxDescriptionChars, true) != nil {
		return errors.New("task name must be nonempty, one line and at most 500 characters; description is at most 30000 characters")
	}
	return nil
}

func (in statusArgs) validate() error {
	if err := validID(in.TaskID); err != nil {
		return err
	}
	if strings.TrimSpace(in.Status) == "" || validText(in.Status, maxStatusChars, false) != nil {
		return errors.New("status must be nonempty, one line and at most 100 characters")
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	return describeActionWithToken(name, raw, "")
}

func describeActionWithToken(name string, raw json.RawMessage, token string) (map[string]any, error) {
	var summary string
	switch name {
	case "clickup_create_task":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = "Create ClickUp task in list " + redactedInline(in.ListID, token) + "\nTitle: " + redactedInline(in.Name, token)
		if in.Description != "" {
			summary += "\nDescription: " + redactedMultiline(in.Description, token)
		}
	case "clickup_update_status":
		var in statusArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = "Update ClickUp task " + redactedInline(in.TaskID, token) + " to status " + redactedInline(in.Status, token)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	c, hub, store := a.snapshot()
	var preflight func(context.Context) error
	var fn func() (string, error)
	var keyArgs any
	switch name {
	case "clickup_create_task":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		keyArgs = in
		var assigneeID int64
		preflight = func(pctx context.Context) error {
			me, err := c.user(pctx)
			if err != nil {
				a.recordFor(c, err)
				return err
			}
			list, err := c.list(pctx, in.ListID)
			if err != nil {
				a.recordFor(c, err)
				return err
			}
			if list.Archived {
				return errors.New("cannot create a task in an archived ClickUp list")
			}
			assigneeID = me.ID
			return nil
		}
		fn = func() (string, error) {
			item, err := c.createTask(ctx, in.ListID, assigneeID, in.Name, in.Description)
			if err != nil {
				a.recordFor(c, err)
				return "", err
			}
			a.recordFor(c, nil)
			return "Created ClickUp task " + redactedInline(item.ID, c.token) + ": " + redactedInline(item.Name, c.token), nil
		}
	case "clickup_update_status":
		var in statusArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		keyArgs = in
		fn = func() (string, error) {
			if _, err := c.updateStatus(ctx, in.TaskID, in.Status); err != nil {
				a.recordFor(c, err)
				return "", err
			}
			a.recordFor(c, nil)
			return "Updated ClickUp task " + redactedInline(in.TaskID, c.token) + " to status " + redactedInline(in.Status, c.token), nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	keyData, _ := json.Marshal(keyArgs)
	text, replayed, err := store.commitWithPreflight(ctx, requestID, name+":"+string(keyData), preflight, fn)
	if err != nil {
		return nil, err
	}
	if !replayed && hub != nil {
		_ = hub.Invalidate(pageUI)
	}
	return map[string]any{"text": text}, nil
}
