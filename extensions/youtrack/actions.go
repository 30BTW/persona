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
	ProjectID   string `json:"project_id"`
	Summary     string `json:"summary"`
	Description string `json:"description,omitempty"`
}

// maxSummaryChars and maxDescriptionChars bound issue drafts across validation, tool schemas, and page state checks.
const (
	maxSummaryChars     = 500
	maxDescriptionChars = 30000
	maxSummaryDescChars = 300
)

func validText(value string, limit int, multiline bool) error {
	if !utf8.ValidString(value) {
		return errors.New("issue text must be valid UTF-8")
	}
	if len([]rune(value)) > limit {
		return errors.New("issue text exceeds the extension limit")
	}
	for _, r := range value {
		if r == 0 || isBiDiControl(r) || (unicode.IsControl(r) && (!multiline || (r != '\n' && r != '\t'))) {
			return errors.New("issue text contains unsupported control characters")
		}
	}
	return nil
}

func (in createArgs) validate() error {
	if err := validResourceID(in.ProjectID); err != nil {
		return err
	}
	if strings.TrimSpace(in.Summary) == "" ||
		validText(in.Summary, maxSummaryChars, false) != nil ||
		validText(in.Description, maxDescriptionChars, true) != nil {
		return errors.New("summary must be nonempty and at most 500 characters; description is at most 30000 characters")
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "youtrack_create_issue" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	summary := "Create YouTrack issue in project " + sanitizeInline(in.ProjectID) +
		"\nSummary: " + sanitizeInline(in.Summary)
	if desc := clipText(sanitizeInline(in.Description), maxSummaryDescChars); desc != "" {
		summary += "\nDescription: " + desc
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if name != "youtrack_create_issue" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	c, hub, receipts, gen := a.snapshot()
	keyData, _ := json.Marshal(in)
	key := name + ":" + string(keyData)
	fn := func() (string, error) {
		if c == nil || !c.configured() {
			return "", asPreWriteErr(errNotConfigured)
		}
		project, err := c.project(ctx, in.ProjectID)
		if err != nil {
			return "", asPreWriteErr(err)
		}
		if project.Archived {
			return "", asPreWriteErr(errors.New("cannot create an issue in an archived YouTrack project"))
		}
		item, err := c.createIssue(ctx, in.ProjectID, in.Summary, in.Description)
		if err != nil {
			return "", err
		}
		return "Created YouTrack issue " + item.IDReadable + ": " + item.Summary, nil
	}
	text, replayed, err := receipts.commitCtx(ctx, requestID, key, key, fn)
	if err != nil {
		return nil, err
	}
	if !replayed {
		a.record(gen, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
	}
	return map[string]any{"text": text}, nil
}
