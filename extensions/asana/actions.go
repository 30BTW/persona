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
	WorkspaceGID string `json:"workspace_gid"`
	ProjectGID   string `json:"project_gid,omitempty"`
	Name         string `json:"name"`
	Notes        string `json:"notes,omitempty"`
	DueOn        string `json:"due_on,omitempty"`
}

type completeArgs struct {
	TaskGID string `json:"task_gid"`
}

func validText(value string, limit int, multiline bool) error {
	if utf8.RuneCountInString(value) > limit {
		return errors.New("task text exceeds the extension limit")
	}
	if multiline {
		if strings.ContainsFunc(value, isForbiddenMultilineRune) {
			return errors.New("task text contains unsupported control characters")
		}
		return nil
	}
	if strings.ContainsFunc(value, isForbiddenSingleLineRune) {
		return errors.New("task text contains unsupported control characters")
	}
	return nil
}

// The longest task title and workspace name: the validation, the tool schema and the page checks use them.
const (
	maxNameChars          = 500
	maxWorkspaceNameChars = 500
	maxNotesChars         = 10000
)

func (in createArgs) validate() error {
	if err := validGID(in.WorkspaceGID); err != nil {
		return err
	}
	if in.ProjectGID != "" {
		if err := validGID(in.ProjectGID); err != nil {
			return err
		}
	}
	if strings.TrimSpace(in.Name) == "" || validText(in.Name, maxNameChars, false) != nil || validText(in.Notes, maxNotesChars, true) != nil {
		return errors.New("task title must be nonempty, one line and at most 500 characters; notes are at most 10000 characters")
	}
	return validDueDate(in.DueOn)
}

func describeAction(name string, raw json.RawMessage) (actionDescription, error) {
	return describeActionWithToken(name, raw, "")
}

func describeActionWithToken(name string, raw json.RawMessage, token string) (actionDescription, error) {
	var summary string
	switch name {
	case "asana_create_task":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return actionDescription{}, err
		}
		if err := in.validate(); err != nil {
			return actionDescription{}, err
		}
		summary = "Create Asana task assigned to you\nTitle: " + redactedInline(in.Name, token) + "\nWorkspace GID: " + redactedInline(in.WorkspaceGID, token)
		if in.ProjectGID != "" {
			summary += "\nProject GID: " + redactedInline(in.ProjectGID, token)
		}
		if in.DueOn != "" {
			summary += "\nDue: " + redactedInline(in.DueOn, token)
		}
		if in.Notes != "" {
			summary += "\nNotes: " + redactedMultiline(in.Notes, token)
		}
	case "asana_complete_task":
		var in completeArgs
		if err := decode(raw, &in); err != nil {
			return actionDescription{}, err
		}
		if err := validGID(in.TaskGID); err != nil {
			return actionDescription{}, err
		}
		summary = "Mark Asana task " + redactedInline(in.TaskGID, token) + " complete"
	default:
		return actionDescription{}, fmt.Errorf("unknown action %q", name)
	}
	return actionDescription{
		Action:  actionMeta{Name: name, Visible: "owner"},
		Summary: summary,
	}, nil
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
		return textResult{}, errors.New("Asana connector is unavailable")
	}
	if !validRequestID(requestID) {
		return textResult{}, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	c, hub, store := a.snapshot()
	if store == nil {
		return textResult{}, errors.New("Asana write receipt store is unavailable")
	}

	var preflight func(context.Context) error
	var mutate func(context.Context) (string, error)
	var keyArgs any
	switch name {
	case "asana_create_task":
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
			if in.ProjectGID == "" {
				return nil
			}
			proj, err := c.project(callCtx, in.ProjectGID)
			a.record(c, err)
			if err != nil {
				return err
			}
			if proj.Archived || proj.Workspace == nil || proj.Workspace.GID != in.WorkspaceGID {
				return errors.New("project must be active and belong to the selected workspace; no task was created")
			}
			return nil
		}
		mutate = func(callCtx context.Context) (string, error) {
			item, err := c.createTask(callCtx, in.WorkspaceGID, in.ProjectGID, in.Name, in.Notes, in.DueOn)
			a.record(c, err)
			if err != nil {
				return "", err
			}
			title := clipText(redactedInline(item.Name, c.token), maxNameChars)
			if title == "" {
				title = clipText(redactedInline(in.Name, c.token), maxNameChars)
			}
			return "Created Asana task: " + title, nil
		}
	case "asana_complete_task":
		var in completeArgs
		if err := decode(raw, &in); err != nil {
			return textResult{}, err
		}
		if err := validGID(in.TaskGID); err != nil {
			return textResult{}, err
		}
		keyArgs = in
		preflight = func(context.Context) error {
			return c.configError()
		}
		mutate = func(callCtx context.Context) (string, error) {
			if _, err := c.completeTask(callCtx, in.TaskGID); err != nil {
				a.record(c, err)
				return "", err
			}
			a.record(c, nil)
			return "Marked Asana task complete: " + in.TaskGID, nil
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
