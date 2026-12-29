package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Changing assistant.readonly_mode loosens or restores a protection: the card names both values, a batch gets the same
// edit, and nothing marks the change as one that may be saved without asking.
func TestPrepareReadonlyMode(t *testing.T) {
	for _, tc := range []struct {
		raw, before, want, summary string
		noStore, bad               bool
	}{
		{raw: `"prompt"`, before: "sandbox", want: "prompt"},
		{raw: `"sandbox"`, before: "prompt", want: "sandbox"},
		{raw: `"sandbox"`, before: "sandbox", summary: "assistant.readonly_mode is unchanged"},
		{raw: `"prompt"`, before: "sandbox", noStore: true, bad: true},
		{raw: `"off"`, before: "sandbox", bad: true},
		{raw: `""`, before: "sandbox", bad: true},
		{raw: `null`, before: "sandbox", bad: true},
		{raw: `true`, before: "sandbox", bad: true},
	} {
		t.Run(tc.raw+" over "+tc.before, func(t *testing.T) {
			saved, told := "", false
			save := func(_ context.Context, edit func(*string) error) error { return edit(&saved) }
			change, assign, err := PrepareReadonlyMode(json.RawMessage(tc.raw), tc.before, func() bool { return !tc.noStore },
				save, func(context.Context) { told = true }, func(v *string, mode string) { *v = mode })
			if (err != nil) != tc.bad || change.Summary() != tc.summary || change.ReversibleImage() != nil {
				t.Fatalf("change = %+v, %v", change, err)
			}
			if (assign != nil) != (tc.want != "") || (change.ApplyFunc() != nil) != (tc.want != "") {
				t.Fatalf("a change to %q has apply %t and a batch edit %t", tc.want, change.ApplyFunc() != nil, assign != nil)
			}
			if tc.want == "" {
				return
			}
			if card := change.CardText()(i18n.En); !strings.Contains(card, tc.before) || !strings.Contains(card, tc.want) {
				t.Fatalf("the card does not name both values: %q", card)
			}
			if done, err := change.ApplyFunc()(t.Context()); err != nil || saved != tc.want || !told || !strings.Contains(done, tc.want) {
				t.Fatalf("apply = %q, %v; saved %q, told %t", done, err, saved, told)
			}
			batch := tc.before
			if err := assign(&batch); err != nil || batch != tc.want {
				t.Fatalf("batch edit = %q, %v", batch, err)
			}
		})
	}
}
