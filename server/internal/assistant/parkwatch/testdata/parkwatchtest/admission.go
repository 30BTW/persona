// Package parkwatchtest supplies parking fixtures and assertions for the Assistant admission tests.
//
//persona:layer testkit
package parkwatchtest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// CheckReminderOnly exercises repeated admission and the due reminder through the caller's real review ledger.
func CheckReminderOnly[Park, Check, Reading, Review any](t *testing.T,
	admit func(Park, []Check, bool) (*Reading, error), reviews *[]Review,
	entry func(context.Context, *Review) *prompts.SuperviseParked, record func(Park, *Reading) (Review, int)) {
	t.Helper()
	for _, tc := range []struct{ kind, prEvent string }{
		{"pr_event", ""}, {"merge_review", ""}, {"person_reply", ""}, {"external_event", "merged"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			p := decodePark[Park](t, fmt.Sprintf(`"reason":"Still waiting","evidence":{"kind":%q,"target":"external decision","pr_event":%q}`, tc.kind, tc.prEvent))
			*reviews = nil
			for count := 1; count <= 7; count++ {
				reading, err := admit(p, nil, false)
				if err != nil || reading == nil {
					t.Fatalf("event wait blocked at reading %d: %v", count, err)
				}
				review, got := record(p, reading)
				if got != count {
					t.Fatalf("event reading count = %d, want %d", got, count)
				}
				*reviews = append(*reviews, review)
			}
			got := entry(t.Context(), &(*reviews)[len(*reviews)-1])
			if !got.ReminderOnly || got.Left != 1 || !strings.Contains(got.Reason, "No progress: 7") {
				t.Fatalf("seventh event wait must only remind: %+v", got)
			}
		})
	}
}

// CheckAdvice covers both policies and the successful task_review receipt for an unwatched external wait.
func CheckAdvice[Park any](t *testing.T, render func(string, Park, *time.Location, bool) string, receipt string, err error, open bool) {
	t.Helper()
	const advice = "add evidence.watch"
	t.Run("accepted_without_watch", func(t *testing.T) {
		if err != nil || !open || !strings.Contains(receipt, advice) {
			t.Fatalf("unwatched external wait must stay parked and offer advice: open=%v, receipt=%q, err=%v", open, receipt, err)
		}
	})
	for _, tc := range []struct {
		name, wait, evidence string
		want                 bool
	}{
		{"external_event", "external_event", `{"kind":"external_event"}`, true},
		{"legacy_external_event", "external_event", `null`, true},
		{"command_watch", "external_event", `{"kind":"watch","watch":{}}`, false},
		{"person_reply", "someone_else", `{"kind":"person_reply"}`, false},
		{"date", "date", `{"kind":"date"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := decodePark[Park](t, fmt.Sprintf(`"waiting_on":%q,"evidence":%s`, tc.wait, tc.evidence))
			for _, modelLed := range []bool{false, true} {
				answer := render("todo_test", p, time.UTC, modelLed)
				if got := strings.Contains(answer, advice); got != tc.want {
					t.Fatalf("modelLed=%v advice=%v, want %v: %s", modelLed, got, tc.want, answer)
				}
			}
		})
	}
}

func decodePark[Park any](t *testing.T, fields string) Park {
	t.Helper()
	var p Park
	data := `{"count":1,"until":"2026-01-01T12:00:00Z",` + fields + `}`
	if err := json.Unmarshal([]byte(data), &p); err != nil {
		t.Fatal(err)
	}
	return p
}
