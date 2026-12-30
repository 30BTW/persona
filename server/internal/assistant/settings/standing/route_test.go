// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

type conditionSource struct {
	pr  map[string]any
	err error
}

func (c *conditionSource) Store() platform.Store { return nil }

func (c *conditionSource) Call(_ context.Context, _ string, method string, _ any, out any) error {
	if method != "git.pr" {
		return errors.New("unexpected device call: " + method)
	}
	if c.err != nil {
		return c.err
	}
	raw, err := json.Marshal(map[string]any{"pr": c.pr})
	if err != nil {
		return err
	}
	*out.(*json.RawMessage) = raw
	return nil
}

func TestStandingAuthorizationConditions(t *testing.T) {
	for _, test := range []string{"pass", "pending", "empty", "incomplete", "conflict", "unknown", "wrong_pr", "unavailable", "draft", "closed"} {
		t.Run(test, func(t *testing.T) {
			pr := map[string]any{
				"url":             "https://github.com/example/app/pull/12",
				"head_oid":        "abc123",
				"state":           "OPEN",
				"mergeable":       "MERGEABLE",
				"checks_complete": true,
				"checks":          []map[string]string{{"state": "pass"}},
			}
			switch test {
			case "pending":
				pr["checks"] = []map[string]string{{"state": "pending"}}
			case "empty":
				pr["checks"] = []any{}
			case "incomplete":
				pr["checks_complete"] = false
			case "conflict":
				pr["mergeable"] = "CONFLICTING"
			case "draft":
				pr["draft"] = true
			case "closed":
				pr["state"] = "MERGED"
			}
			source := &conditionSource{pr: pr}
			if test == "unavailable" {
				source.err = errors.New("offline")
			}
			conds := []string{"ci_green", "no_conflicts"}
			if test == "unknown" {
				conds = append(conds, "trust me")
			}
			target := "https://github.com/example/app/pull/12"
			if test == "wrong_pr" {
				target = "https://github.com/example/another/pull/12"
			}
			if got := conditions(context.Background(), source, "box", "/code/app", "merge", target, conds); got != (test == "pass") {
				t.Fatalf("verified=%v", got)
			}
		})
	}
}
