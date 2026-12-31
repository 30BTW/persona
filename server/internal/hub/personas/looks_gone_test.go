package personas

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLooksGoneLeavesChoiceOnReadFailureAndKeepsAReappearedLook(t *testing.T) {
	for _, tc := range []struct {
		name      string
		readErr   error
		available []string
		wantWrite bool
	}{
		{"read failure", errors.New("temporary settings failure"), nil, false},
		{"look reappeared", nil, []string{"aurora"}, false},
		{"gone for good", nil, []string{"persona"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes int
			env := LooksGoneEnv[string]{
				Enabled: true,
				BeginOrDefer: func(func()) bool {
					return true
				},
				End: func() {},
				Choice: func(context.Context) (string, bool, error) {
					return "aurora", true, tc.readErr
				},
				Looks: func() []string { return tc.available },
				ID:    func(id string) string { return id },
				ChooseDefault: func(context.Context, []string) error {
					writes++
					return nil
				},
			}
			var state LooksGone[string]
			state.Check(context.Background(), []string{"aurora"}, env)
			if (writes == 1) != tc.wantWrite {
				t.Fatalf("default writes = %d, want %v", writes, tc.wantWrite)
			}
		})
	}
}

func TestLooksGoneDefersWhilePausedAndResumeTakesTheListWithoutTheLock(t *testing.T) {
	var state LooksGone[string]
	paused := true
	env := LooksGoneEnv[string]{
		Enabled: true,
		BeginOrDefer: func(onPaused func()) bool {
			if paused {
				onPaused()
				return false
			}
			return true
		},
		End: func() {},
		Choice: func(context.Context) (string, bool, error) {
			return "aurora", true, nil
		},
		Looks:         func() []string { return nil },
		ID:            func(id string) string { return id },
		ChooseDefault: func(context.Context, []string) error { return nil },
	}
	state.Check(context.Background(), []string{"aurora"}, env)
	if got := len(state.TakePending()); got != 1 {
		t.Fatalf("pending ids = %d, want 1", got)
	}
	state.Check(context.Background(), []string{"pebble"}, env)
	paused = false
	if got := state.TakePending(); len(got) != 1 || got[0] != "pebble" {
		t.Fatalf("resume list = %v", got)
	}
	if got := state.TakePending(); len(got) != 0 {
		t.Fatalf("list taken twice: %v", got)
	}
}

func TestLooksGoneLogsChoiceFailure(t *testing.T) {
	var logs strings.Builder
	env := LooksGoneEnv[string]{
		Enabled:       true,
		BeginOrDefer:  func(func()) bool { return true },
		End:           func() {},
		Choice:        func(context.Context) (string, bool, error) { return "", false, errors.New("read failed") },
		Looks:         func() []string { return nil },
		ID:            func(id string) string { return id },
		ChooseDefault: func(context.Context, []string) error { return nil },
		Logf: func(format string, args ...any) {
			logs.WriteString("logged")
		},
	}
	var state LooksGone[string]
	state.Check(context.Background(), []string{"aurora"}, env)
	if logs.Len() == 0 {
		t.Fatal("read failure was not logged")
	}
}
