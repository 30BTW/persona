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

type approveArgs struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
}

type commentArgs struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
	Body   string `json:"body"`
}

type reviewArgs struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
	Body   string `json:"body,omitempty"`
}

type actionDescriptor struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type describeActionResult struct {
	Action  actionDescriptor `json:"action"`
	Summary string           `json:"summary"`
}

type actionResult struct {
	Text string `json:"text"`
}

func validateTarget(owner, repo string, number int64) error {
	if err := validRepo(owner, repo); err != nil {
		return err
	}
	if number <= 0 {
		return errors.New("pull request number must be positive")
	}
	return nil
}

const maxCommentChars = 10000

func validComment(body string) error {
	if !utf8.ValidString(body) || strings.TrimSpace(body) == "" || len([]rune(body)) > maxCommentChars {
		return errors.New("comment must be nonempty and at most 10000 characters")
	}
	for _, r := range body {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\t') || isBiDiControl(r) || isLineBreakControl(r) {
			return errors.New("comment contains unsupported control characters")
		}
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (describeActionResult, error) {
	var summary string
	switch name {
	case "gitea_approve":
		var in approveArgs
		if err := decode(raw, &in); err != nil {
			return describeActionResult{}, err
		}
		if err := validateTarget(in.Owner, in.Repo, in.Number); err != nil {
			return describeActionResult{}, err
		}
		summary = fmt.Sprintf("Submit an APPROVED review for PR #%d in %s/%s", in.Number, in.Owner, in.Repo)
	case "gitea_comment":
		var in commentArgs
		if err := decode(raw, &in); err != nil {
			return describeActionResult{}, err
		}
		if err := validateTarget(in.Owner, in.Repo, in.Number); err != nil {
			return describeActionResult{}, err
		}
		if err := validComment(in.Body); err != nil {
			return describeActionResult{}, err
		}
		summary = fmt.Sprintf("Comment on PR #%d in %s/%s\n\n%s", in.Number, in.Owner, in.Repo, in.Body)
	default:
		return describeActionResult{}, fmt.Errorf("unknown action %q", name)
	}
	return describeActionResult{
		Action:  actionDescriptor{Name: name, Visible: "owner"},
		Summary: summary,
	}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (actionResult, error) {
	if err := validRequestID(requestID); err != nil {
		return actionResult{}, err
	}
	cli, hub, store := a.snapshot()
	var (
		keyPayload any
		fn         func() (string, error)
	)
	switch name {
	case "gitea_approve":
		var in approveArgs
		if err := decode(raw, &in); err != nil {
			return actionResult{}, err
		}
		if err := validateTarget(in.Owner, in.Repo, in.Number); err != nil {
			return actionResult{}, err
		}
		keyPayload = in
		fn = func() (string, error) {
			err := cli.approve(ctx, in.Owner, in.Repo, in.Number)
			if err != nil {
				a.record(err)
				return "", err
			}
			return fmt.Sprintf("Approved PR #%d", in.Number), nil
		}
	case "gitea_comment":
		var in commentArgs
		if err := decode(raw, &in); err != nil {
			return actionResult{}, err
		}
		if err := validateTarget(in.Owner, in.Repo, in.Number); err != nil {
			return actionResult{}, err
		}
		if err := validComment(in.Body); err != nil {
			return actionResult{}, err
		}
		keyPayload = in
		fn = func() (string, error) {
			if _, err := cli.comment(ctx, in.Owner, in.Repo, in.Number, in.Body); err != nil {
				a.record(err)
				return "", err
			}
			return fmt.Sprintf("Commented on PR #%d", in.Number), nil
		}
	default:
		return actionResult{}, fmt.Errorf("unknown action %q", name)
	}
	keyData, err := json.Marshal(keyPayload)
	if err != nil {
		return actionResult{}, err
	}
	text, replayed, err := store.commitWithPreflight(ctx, requestID, name+":"+string(keyData), cli.validateConfig, fn)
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
