package sessionexec

import (
	"context"
	"errors"
	"testing"
)

func TestClassifyStopPaneRecheck(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stillRunning bool
		curPane      string
		paneHasAgent bool
		paneOwner    string
		want         StopPaneCheckOutcome
	}{
		{"same pane confirmed", true, "w1:p1", true, "s1", StopPaneConfirmed},
		{"moved to another pane", true, "w1:p2", false, "", StopPaneChanged},
		{"exited and pane reused by another agent", false, "", true, "s2", StopPaneChanged},
		{"exited and pane bound to another owner", false, "", false, "s2", StopPaneChanged},
		{"exited and pane has another agent without session binding", false, "", true, "", StopPaneChanged},
		{"exited to empty shell", false, "", false, "", StopPaneGone},
		{"exited with stale own binding only", false, "", false, "s1", StopPaneGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyStopPaneRecheck("s1", "w1:p1", tc.stillRunning, tc.curPane, tc.paneHasAgent, tc.paneOwner)
			if got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRecheckStopPane(t *testing.T) {
	changedErr := errors.New("terminal_changed")
	absentErr := errors.New("companion_moved")
	refreshErr := errors.New("host_down")

	t.Run("refresh failure blocks without touching pane", func(t *testing.T) {
		proceed, err := RecheckStopPane(t.Context(), "s1", "w1:p1",
			func(context.Context, string) error { return refreshErr },
			func(string) (string, bool) { return "w1:p1", true },
			func(string) (bool, string) { return true, "s1" },
			func() error { return nil },
			func() error { return changedErr },
		)
		if proceed || !errors.Is(err, refreshErr) {
			t.Fatalf("got (%v, %v), want (false, %v)", proceed, err, refreshErr)
		}
	})

	t.Run("pane changed refuses", func(t *testing.T) {
		proceed, err := RecheckStopPane(t.Context(), "s1", "w1:p1",
			func(context.Context, string) error { return nil },
			func(string) (string, bool) { return "", false },
			func(string) (bool, string) { return true, "s2" },
			func() error { return nil },
			func() error { return changedErr },
		)
		if proceed || !errors.Is(err, changedErr) {
			t.Fatalf("got (%v, %v), want (false, %v)", proceed, err, changedErr)
		}
	})

	t.Run("gone invokes absent verdict", func(t *testing.T) {
		proceed, err := RecheckStopPane(t.Context(), "s1", "w1:p1",
			func(context.Context, string) error { return nil },
			func(string) (string, bool) { return "", false },
			func(string) (bool, string) { return false, "" },
			func() error { return absentErr },
			func() error { return changedErr },
		)
		if proceed || !errors.Is(err, absentErr) {
			t.Fatalf("got (%v, %v), want (false, %v)", proceed, err, absentErr)
		}
	})

	t.Run("confirmed proceeds", func(t *testing.T) {
		proceed, err := RecheckStopPane(t.Context(), "s1", "w1:p1",
			func(context.Context, string) error { return nil },
			func(string) (string, bool) { return "w1:p1", true },
			func(string) (bool, string) { return true, "s1" },
			func() error { return nil },
			func() error { return changedErr },
		)
		if !proceed || err != nil {
			t.Fatalf("got (%v, %v), want (true, nil)", proceed, err)
		}
	})
}
