package codexhome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const (
	testGoalShort = "CI is green"
	// i18n-ignore: exact supervised Codex task_goal.md fixture text (#49212).
	testGoalLong = "做完下面每一条，并在最后的回复里给出证据：（1）查清 Windows 启动 Codex 首轮运行中 tab to queue message 导致目标草稿残留在输入框的根因；（2）确保未确认自写目标幂等仅一次安全恢复或清理且绝不阻塞后续 session.send；（3）绝对保护用户自己编写或编辑的草稿不被清空、合并或提交。"
)

func writeTestRollout(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendTestRolloutLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func testUserMessageLine(at time.Time, text string) string {
	line, _ := json.Marshal(map[string]any{
		"timestamp": at.UTC().Format(time.RFC3339Nano),
		"type":      "event_msg",
		"payload": map[string]any{
			"type": "item_completed",
			"item": map[string]any{
				"type":    "UserMessage",
				"id":      "u",
				"content": []any{map[string]any{"type": "text", "text": text}},
			},
		},
	})
	return string(line)
}

func testGoalEventLine(at time.Time, objective string) string {
	line, _ := json.Marshal(map[string]any{
		"timestamp": at.UTC().Format(time.RFC3339Nano),
		"type":      "event_msg",
		"payload": map[string]any{
			"type":     "thread_goal_updated",
			"threadId": "thread-1",
			"goal": map[string]any{
				"threadId":  "thread-1",
				"objective": objective,
				"status":    proto.GoalActive,
				"createdAt": at.Unix(),
				"updatedAt": at.Unix(),
			},
		},
	})
	return string(line)
}

func TestTextGoalActiveTurnTabToQueueShortAndLong(t *testing.T) {
	for _, goal := range []struct {
		name string
		text string
	}{
		{"short", testGoalShort},
		{"long_multi_criterion", testGoalLong},
	} {
		t.Run(goal.name+"/direct_tab_queues_and_empties_composer", func(t *testing.T) {
			path := writeTestRollout(t, testUserMessageLine(time.Now().Add(-time.Minute), "first task prompt"))
			var mu sync.Mutex
			cur := screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
			var gotTabToQueue bool
			var sentKeys [][]string
			var typedTexts []string
			unlocked := false

			ports := NewTextPorts(
				nil,
				func(string) func() { return func() { unlocked = true } },
				func(string) string { return "sess-1" },
				func(context.Context, string) error { return nil },
				func(context.Context, string) (screen.CodexScreen, error) {
					mu.Lock()
					defer mu.Unlock()
					return cur, nil
				},
				func(_ context.Context, _, text string, tabToQueue bool) (string, error) {
					mu.Lock()
					defer mu.Unlock()
					gotTabToQueue = tabToQueue
					// Tab queues the goal and clears the composer immediately.
					cur = screen.CodexScreen{
						View:       screen.CodexComposer,
						Draft:      "",
						Working:    true,
						TabToQueue: true,
						Queued:     []string{text},
					}
					return GoalActionSubmitTab, nil
				},
				func(_ context.Context, _ string, keys ...string) error {
					mu.Lock()
					defer mu.Unlock()
					sentKeys = append(sentKeys, append([]string(nil), keys...))
					return nil
				},
				nil,
				nil,
				func(err error) error { return err },
				func(_, text string) {
					mu.Lock()
					defer mu.Unlock()
					typedTexts = append(typedTexts, text)
				},
				80*time.Millisecond,
				5*time.Millisecond,
				20*time.Millisecond,
				5*time.Millisecond,
			)

			TextGoal(context.Background(), "sess-1", "orca:t1:l1", goal.text, NewStartOutcome(false, true, path, time.Time{}), ports)

			if !gotTabToQueue {
				t.Fatal("expected prompt to be informed of active tab-to-queue footer")
			}
			if !unlocked {
				t.Fatal("write lock was not released")
			}
			if len(sentKeys) != 0 {
				t.Fatalf("unexpected recovery keys after clean tab queue: %v", sentKeys)
			}
			if !slices.Equal(typedTexts, []string{goal.text}) {
				t.Fatalf("typedTexts = %v, want [%q]", typedTexts, goal.text)
			}
		})

		t.Run(goal.name+"/enter_stuck_recovers_once_with_tab", func(t *testing.T) {
			path := writeTestRollout(t, testUserMessageLine(time.Now().Add(-time.Minute), "first task prompt"))
			var mu sync.Mutex
			cur := screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
			var sentKeys [][]string
			var typedTexts []string

			ports := NewTextPorts(
				nil,
				func(string) func() { return func() {} },
				func(string) string { return "sess-1" },
				func(context.Context, string) error { return nil },
				func(context.Context, string) (screen.CodexScreen, error) {
					mu.Lock()
					defer mu.Unlock()
					return cur, nil
				},
				func(_ context.Context, _, text string, _ bool) (string, error) {
					mu.Lock()
					defer mu.Unlock()
					// Simulate host prompt whose Enter did not submit during active turn.
					cur = screen.CodexScreen{View: screen.CodexComposer, Draft: text, Working: true, TabToQueue: true}
					return GoalActionSubmitEnter, nil
				},
				func(_ context.Context, _ string, keys ...string) error {
					mu.Lock()
					defer mu.Unlock()
					sentKeys = append(sentKeys, append([]string(nil), keys...))
					if slices.Equal(keys, []string{GoalActionSubmitTab}) {
						cur = screen.CodexScreen{
							View:       screen.CodexComposer,
							Draft:      "",
							Working:    true,
							TabToQueue: true,
							Queued:     []string{goal.text},
						}
					}
					return nil
				},
				nil,
				nil,
				func(err error) error { return err },
				func(_, text string) {
					mu.Lock()
					defer mu.Unlock()
					typedTexts = append(typedTexts, text)
				},
				80*time.Millisecond,
				5*time.Millisecond,
				20*time.Millisecond,
				5*time.Millisecond,
			)

			TextGoal(context.Background(), "sess-1", "herdr-core:hc-1", goal.text, NewStartOutcome(false, true, path, time.Time{}), ports)

			if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{GoalActionSubmitTab}) {
				t.Fatalf("sentKeys = %v, want single [tab] recovery", sentKeys)
			}
			if !slices.Equal(typedTexts, []string{goal.text}) {
				t.Fatalf("typedTexts = %v, want [%q]", typedTexts, goal.text)
			}
		})
	}

	t.Run("long_paste_chip_under_tab_to_queue_recovers_once_with_tab", func(t *testing.T) {
		path := writeTestRollout(t, testUserMessageLine(time.Now().Add(-time.Minute), "first task prompt"))
		var mu sync.Mutex
		cur := screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
		chip := fmt.Sprintf("[Pasted Content %d chars]", len([]rune(testGoalLong)))
		var sentKeys [][]string

		ports := NewTextPorts(
			nil,
			func(string) func() { return func() {} },
			func(string) string { return "sess-1" },
			func(context.Context, string) error { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				mu.Lock()
				defer mu.Unlock()
				return cur, nil
			},
			func(context.Context, string, string, bool) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				cur = screen.CodexScreen{View: screen.CodexComposer, Draft: chip, Working: true, TabToQueue: true}
				return GoalActionSubmitEnter, nil
			},
			func(_ context.Context, _ string, keys ...string) error {
				mu.Lock()
				defer mu.Unlock()
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				if slices.Equal(keys, []string{GoalActionSubmitTab}) {
					cur = screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
				}
				return nil
			},
			nil,
			nil,
			func(err error) error { return err },
			func(string, string) {},
			80*time.Millisecond,
			5*time.Millisecond,
			20*time.Millisecond,
			5*time.Millisecond,
		)

		TextGoal(context.Background(), "sess-1", "herdr-core:hc-1", testGoalLong, NewStartOutcome(false, true, path, time.Time{}), ports)

		if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{GoalActionSubmitTab}) {
			t.Fatalf("sentKeys = %v, want single [tab] recovery for paste chip", sentKeys)
		}
	})

	t.Run("tab_initial_turn_ended_recovers_once_with_enter", func(t *testing.T) {
		path := writeTestRollout(t, testUserMessageLine(time.Now().Add(-time.Minute), "first task prompt"))
		var mu sync.Mutex
		cur := screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
		var sentKeys [][]string
		var typedTexts []string

		ports := NewTextPorts(
			nil,
			func(string) func() { return func() {} },
			func(string) string { return "sess-1" },
			func(context.Context, string) error { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				mu.Lock()
				defer mu.Unlock()
				return cur, nil
			},
			func(_ context.Context, _, text string, _ bool) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				// Turn finished just before Tab landed: composer is now idle with the goal still inside.
				cur = screen.CodexScreen{View: screen.CodexComposer, Draft: text, Working: false, TabToQueue: false}
				return GoalActionSubmitTab, nil
			},
			func(_ context.Context, _ string, keys ...string) error {
				mu.Lock()
				defer mu.Unlock()
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				if slices.Equal(keys, []string{GoalActionSubmitEnter}) {
					cur = screen.CodexScreen{View: screen.CodexComposer, Draft: ""}
				}
				return nil
			},
			nil,
			nil,
			func(err error) error { return err },
			func(_, text string) {
				mu.Lock()
				defer mu.Unlock()
				typedTexts = append(typedTexts, text)
			},
			80*time.Millisecond,
			5*time.Millisecond,
			20*time.Millisecond,
			5*time.Millisecond,
		)

		TextGoal(context.Background(), "sess-1", "orca:t1:l1", testGoalLong, NewStartOutcome(false, true, path, time.Time{}), ports)

		if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{GoalActionSubmitEnter}) {
			t.Fatalf("sentKeys = %v, want single [enter] recovery once turn became idle", sentKeys)
		}
		if !slices.Equal(typedTexts, []string{testGoalLong}) {
			t.Fatalf("typedTexts = %v, want [%q]", typedTexts, testGoalLong)
		}
	})
}

func TestStartGoalNativeSlashCommandNeverUsesTabAndRecoversOnceWithEnter(t *testing.T) {
	path := writeTestRollout(t)
	var mu sync.Mutex
	cur := screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
	var sentKeys [][]string
	var loggedGoal *proto.GoalInfo

	confirm := func(ctx context.Context, pane, rollout, cmd string, typedAt time.Time, preEmpty bool) (bool, *proto.GoalInfo, bool, error) {
		return ConfirmSubmitted(ctx, pane, rollout, cmd, typedAt, preEmpty, NewConfirmPorts(
			func(string, time.Time) *proto.GoalInfo { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				mu.Lock()
				defer mu.Unlock()
				return cur, nil
			},
			func(_ context.Context, _ string, keys ...string) error {
				mu.Lock()
				defer mu.Unlock()
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				if slices.Equal(keys, []string{GoalActionSubmitEnter}) {
					cur = screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
					appendTestRolloutLine(t, path, testGoalEventLine(time.Now(), testGoalLong))
				}
				return nil
			},
			nil,
			nil,
			func(err error) error { return err },
			80*time.Millisecond,
			5*time.Millisecond,
		))
	}

	ports := NewStartPorts(
		nil,
		func(string) string { return path },
		func(string) string { return "0.174.0" },
		[3]int{0, 169, 0},
		func(context.Context, string) error { return nil },
		func(context.Context, string) (screen.CodexScreen, error) {
			mu.Lock()
			defer mu.Unlock()
			return cur, nil
		},
		func(_ context.Context, _, cmd string) error {
			mu.Lock()
			defer mu.Unlock()
			// Simulate swallowed Enter leaving /goal stuck while tab to queue message is displayed.
			cur = screen.CodexScreen{View: screen.CodexComposer, Draft: cmd, Working: true, TabToQueue: true}
			return nil
		},
		func(error) error { return nil },
		confirm,
		func(p string, since time.Time) *proto.GoalInfo {
			if GoalSet(p, since) {
				return &proto.GoalInfo{Objective: testGoalLong, Status: proto.GoalActive}
			}
			return nil
		},
		func(string, string) {},
		func(_, _ string, g *proto.GoalInfo) { loggedGoal = g },
		100*time.Millisecond,
		5*time.Millisecond,
	)

	out := StartGoal(context.Background(), "sess-1", "orca:t1:l1", testGoalLong, func() {}, ports)

	if !out.Set() || out.Fallback() {
		t.Fatalf("StartGoal outcome = %+v, want set=true fallback=false", out)
	}
	if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{GoalActionSubmitEnter}) {
		t.Fatalf("sentKeys = %v, want single [enter] (never tab for /goal)", sentKeys)
	}
	if loggedGoal == nil || loggedGoal.Objective != testGoalLong {
		t.Fatalf("loggedGoal = %+v, want objective %q", loggedGoal, testGoalLong)
	}
}

func TestGoalRecoverySkipsKeysWhenAlreadyDeliveredOrQueued(t *testing.T) {
	t.Run("native_goal_already_in_rollout", func(t *testing.T) {
		path := writeTestRollout(t)
		cmd := "/goal " + testGoalShort
		typedAt := time.Now()
		appendTestRolloutLine(t, path, testGoalEventLine(typedAt, testGoalShort))
		var sentKeys [][]string

		recorded, _, cleared, err := ConfirmSubmitted(context.Background(), "orca:t1:l1", path, cmd, typedAt, true, NewConfirmPorts(
			func(string, time.Time) *proto.GoalInfo { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: cmd, Working: true, TabToQueue: true}, nil
			},
			func(_ context.Context, _ string, keys ...string) error {
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				return nil
			},
			nil,
			nil,
			func(err error) error { return err },
			80*time.Millisecond,
			5*time.Millisecond,
		))
		if err != nil || !recorded || cleared {
			t.Fatalf("recorded=%v cleared=%v err=%v, want recorded=true cleared=false err=nil", recorded, cleared, err)
		}
		if len(sentKeys) != 0 {
			t.Fatalf("rollout-confirmed goal must never press recovery keys, got %v", sentKeys)
		}
	})

	t.Run("text_goal_already_in_rollout", func(t *testing.T) {
		path := writeTestRollout(t, testUserMessageLine(time.Now().Add(-time.Minute), "first task prompt"))
		var sentKeys [][]string
		var typedTexts []string

		ports := NewTextPorts(
			nil,
			func(string) func() { return func() {} },
			func(string) string { return "sess-1" },
			func(context.Context, string) error { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: testGoalShort, Working: true, TabToQueue: true}, nil
			},
			func(context.Context, string, string, bool) (string, error) {
				appendTestRolloutLine(t, path, testUserMessageLine(time.Now(), testGoalShort))
				return GoalActionSubmitEnter, nil
			},
			func(_ context.Context, _ string, keys ...string) error {
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				return nil
			},
			nil,
			nil,
			func(err error) error { return err },
			func(_, text string) { typedTexts = append(typedTexts, text) },
			80*time.Millisecond,
			5*time.Millisecond,
			20*time.Millisecond,
			5*time.Millisecond,
		)
		// Allow pre-typing screen check to pass as empty before prompt writes the rollout line.
		reads := 0
		ports.readScreen = func(context.Context, string) (screen.CodexScreen, error) {
			reads++
			if reads == 1 {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}, nil
			}
			return screen.CodexScreen{View: screen.CodexComposer, Draft: testGoalShort, Working: true, TabToQueue: true}, nil
		}

		TextGoal(context.Background(), "sess-1", "orca:t1:l1", testGoalShort, NewStartOutcome(false, true, path, time.Time{}), ports)

		if len(sentKeys) != 0 {
			t.Fatalf("rollout-confirmed text goal must never press recovery keys, got %v", sentKeys)
		}
		if !slices.Equal(typedTexts, []string{testGoalShort}) {
			t.Fatalf("typedTexts = %v, want [%q]", typedTexts, testGoalShort)
		}
	})

	t.Run("text_goal_already_in_screen_queue", func(t *testing.T) {
		path := writeTestRollout(t, testUserMessageLine(time.Now().Add(-time.Minute), "first task prompt"))
		var sentKeys [][]string
		var typedTexts []string
		reads := 0
		truncatedPreview := string([]rune(testGoalLong)[:18]) + "…"

		ports := NewTextPorts(
			nil,
			func(string) func() { return func() {} },
			func(string) string { return "sess-1" },
			func(context.Context, string) error { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				reads++
				if reads == 1 {
					return screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}, nil
				}
				return screen.CodexScreen{
					View:       screen.CodexComposer,
					Draft:      "new user draft started after queue",
					Working:    true,
					TabToQueue: true,
					Queued:     []string{truncatedPreview},
				}, nil
			},
			func(context.Context, string, string, bool) (string, error) { return GoalActionSubmitTab, nil },
			func(_ context.Context, _ string, keys ...string) error {
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				return nil
			},
			nil,
			nil,
			func(err error) error { return err },
			func(_, text string) { typedTexts = append(typedTexts, text) },
			80*time.Millisecond,
			5*time.Millisecond,
			20*time.Millisecond,
			5*time.Millisecond,
		)

		TextGoal(context.Background(), "sess-1", "orca:t1:l1", testGoalLong, NewStartOutcome(false, true, path, time.Time{}), ports)

		if len(sentKeys) != 0 {
			t.Fatalf("already-queued text goal must never press keys or touch composer, got %v", sentKeys)
		}
		if !slices.Equal(typedTexts, []string{testGoalLong}) {
			t.Fatalf("typedTexts = %v, want [%q]", typedTexts, testGoalLong)
		}
	})
}

func TestUnconfirmedOwnedGoalClearsOnceToPreventSendDeadlock(t *testing.T) {
	t.Run("native_goal_clears_after_failed_enter_recovery", func(t *testing.T) {
		path := writeTestRollout(t)
		var mu sync.Mutex
		cur := screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
		var sentKeys [][]string
		typedCalled := false

		confirm := func(ctx context.Context, pane, rollout, cmd string, typedAt time.Time, preEmpty bool) (bool, *proto.GoalInfo, bool, error) {
			return ConfirmSubmitted(ctx, pane, rollout, cmd, typedAt, preEmpty, NewConfirmPorts(
				func(string, time.Time) *proto.GoalInfo { return nil },
				func(context.Context, string) (screen.CodexScreen, error) {
					mu.Lock()
					defer mu.Unlock()
					return cur, nil
				},
				func(_ context.Context, _ string, keys ...string) error {
					mu.Lock()
					defer mu.Unlock()
					sentKeys = append(sentKeys, append([]string(nil), keys...))
					if slices.Equal(keys, []string{"ctrl+k", "ctrl+u"}) {
						cur = screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
					}
					return nil
				},
				nil,
				nil,
				func(err error) error { return err },
				60*time.Millisecond,
				5*time.Millisecond,
			))
		}

		ports := NewStartPorts(
			nil,
			func(string) string { return path },
			func(string) string { return "0.174.0" },
			[3]int{0, 169, 0},
			func(context.Context, string) error { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				mu.Lock()
				defer mu.Unlock()
				return cur, nil
			},
			func(_ context.Context, _, cmd string) error {
				mu.Lock()
				defer mu.Unlock()
				cur = screen.CodexScreen{View: screen.CodexComposer, Draft: cmd, Working: true, TabToQueue: true}
				return nil
			},
			func(error) error { return nil },
			confirm,
			func(string, time.Time) *proto.GoalInfo { return nil },
			func(string, string) { typedCalled = true },
			func(string, string, *proto.GoalInfo) {},
			50*time.Millisecond,
			5*time.Millisecond,
		)

		out := StartGoal(context.Background(), "sess-1", "orca:t1:l1", testGoalLong, func() {}, ports)

		if out.Set() || out.Fallback() {
			t.Fatalf("outcome after cleared failed submit = %+v, want zero (no duplicate fallback)", out)
		}
		if typedCalled {
			t.Fatal("cleared unconfirmed command must not be marked typed")
		}
		if len(sentKeys) != 2 || !slices.Equal(sentKeys[0], []string{GoalActionSubmitEnter}) || !slices.Equal(sentKeys[1], []string{"ctrl+k", "ctrl+u"}) {
			t.Fatalf("sentKeys = %v, want [[enter] [ctrl+k ctrl+u]]", sentKeys)
		}
		mu.Lock()
		finalDraft := cur.Draft
		mu.Unlock()
		if finalDraft != "" {
			t.Fatalf("composer still blocked with draft %q", finalDraft)
		}
	})

	t.Run("text_goal_clears_after_failed_tab_recovery", func(t *testing.T) {
		path := writeTestRollout(t, testUserMessageLine(time.Now().Add(-time.Minute), "first task prompt"))
		var mu sync.Mutex
		cur := screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
		var sentKeys [][]string
		typedCalled := false

		ports := NewTextPorts(
			nil,
			func(string) func() { return func() {} },
			func(string) string { return "sess-1" },
			func(context.Context, string) error { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				mu.Lock()
				defer mu.Unlock()
				return cur, nil
			},
			func(_ context.Context, _, text string, _ bool) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				cur = screen.CodexScreen{View: screen.CodexComposer, Draft: text, Working: true, TabToQueue: true}
				return GoalActionSubmitEnter, nil
			},
			func(_ context.Context, _ string, keys ...string) error {
				mu.Lock()
				defer mu.Unlock()
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				if slices.Equal(keys, []string{"ctrl+k", "ctrl+u"}) {
					cur = screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
				}
				return nil
			},
			nil,
			nil,
			func(err error) error { return err },
			func(string, string) { typedCalled = true },
			60*time.Millisecond,
			5*time.Millisecond,
			20*time.Millisecond,
			5*time.Millisecond,
		)

		TextGoal(context.Background(), "sess-1", "herdr-core:hc-1", testGoalLong, NewStartOutcome(false, true, path, time.Time{}), ports)

		if typedCalled {
			t.Fatal("cleared unconfirmed text goal must not be marked typed")
		}
		if len(sentKeys) != 2 || !slices.Equal(sentKeys[0], []string{GoalActionSubmitTab}) || !slices.Equal(sentKeys[1], []string{"ctrl+k", "ctrl+u"}) {
			t.Fatalf("sentKeys = %v, want [[tab] [ctrl+k ctrl+u]]", sentKeys)
		}
		mu.Lock()
		finalDraft := cur.Draft
		mu.Unlock()
		if finalDraft != "" {
			t.Fatalf("composer still blocked with draft %q", finalDraft)
		}
	})

	t.Run("stuck_even_after_clear_stops_boundedly", func(t *testing.T) {
		path := writeTestRollout(t, testUserMessageLine(time.Now().Add(-time.Minute), "first task prompt"))
		var mu sync.Mutex
		cur := screen.CodexScreen{View: screen.CodexComposer, Draft: "", Working: true, TabToQueue: true}
		var sentKeys [][]string
		prompts := 0

		ports := NewTextPorts(
			nil,
			func(string) func() { return func() {} },
			func(string) string { return "sess-1" },
			func(context.Context, string) error { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				mu.Lock()
				defer mu.Unlock()
				return cur, nil
			},
			func(_ context.Context, _, text string, _ bool) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				prompts++
				cur = screen.CodexScreen{View: screen.CodexComposer, Draft: text, Working: true, TabToQueue: true}
				return GoalActionSubmitEnter, nil
			},
			func(_ context.Context, _ string, keys ...string) error {
				mu.Lock()
				defer mu.Unlock()
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				return nil // screen intentionally stays stuck
			},
			nil,
			nil,
			func(err error) error { return err },
			func(string, string) {},
			60*time.Millisecond,
			5*time.Millisecond,
			20*time.Millisecond,
			5*time.Millisecond,
		)

		TextGoal(context.Background(), "sess-1", "herdr-core:hc-1", testGoalShort, NewStartOutcome(false, true, path, time.Time{}), ports)

		if prompts != 1 {
			t.Fatalf("prompts = %d, want 1", prompts)
		}
		if len(sentKeys) != 2 || !slices.Equal(sentKeys[0], []string{GoalActionSubmitTab}) || !slices.Equal(sentKeys[1], []string{"ctrl+k", "ctrl+u"}) {
			t.Fatalf("sentKeys = %v, want bounded [[tab] [ctrl+k ctrl+u]]", sentKeys)
		}
	})
}

func TestUserDraftAbsoluteProtection(t *testing.T) {
	t.Run("user_draft_arrives_between_checkReady_and_readScreen", func(t *testing.T) {
		path := writeTestRollout(t)
		prompts := 0
		keys := 0
		ports := NewTextPorts(
			nil,
			func(string) func() { return func() {} },
			func(string) string { return "sess-1" },
			func(context.Context, string) error { return nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: "user started typing", Working: true, TabToQueue: true}, nil
			},
			func(context.Context, string, string, bool) (string, error) {
				prompts++
				return GoalActionSubmitTab, nil
			},
			func(context.Context, string, ...string) error {
				keys++
				return nil
			},
			nil, nil, func(err error) error { return err }, func(string, string) {},
			60*time.Millisecond, 5*time.Millisecond, 20*time.Millisecond, 5*time.Millisecond,
		)

		TextGoal(context.Background(), "sess-1", "orca:t1:l1", testGoalLong, NewStartOutcome(false, true, path, time.Time{}), ports)

		if prompts != 0 || keys != 0 {
			t.Fatalf("touched user draft: prompts=%d keys=%d", prompts, keys)
		}
	})

	for _, tc := range []struct {
		name     string
		preEmpty bool
		screen   screen.CodexScreen
	}{
		{
			name:     "user_replaces_stuck_goal_with_own_draft",
			preEmpty: true,
			screen:   screen.CodexScreen{View: screen.CodexComposer, Draft: "my own unfinished note", Working: true, TabToQueue: true},
		},
		{
			name:     "user_appends_to_stuck_goal",
			preEmpty: true,
			screen:   screen.CodexScreen{View: screen.CodexComposer, Draft: testGoalLong + " also check docs", Working: true, TabToQueue: true},
		},
		{
			name:     "user_deletes_part_of_stuck_goal",
			preEmpty: true,
			screen:   screen.CodexScreen{View: screen.CodexComposer, Draft: string([]rune(testGoalLong)[:12]), Working: true, TabToQueue: true},
		},
		{
			name:     "approval_dialog_covers_composer",
			preEmpty: true,
			screen:   screen.CodexScreen{View: screen.CodexApproval},
		},
		{
			name:     "question_overlay_covers_composer",
			preEmpty: true,
			screen:   screen.CodexScreen{View: screen.CodexQuestion},
		},
		{
			name:     "transcript_pager_covers_composer",
			preEmpty: true,
			screen:   screen.CodexScreen{View: screen.CodexTranscript},
		},
		{
			name:     "unverified_pre_empty_fails_closed",
			preEmpty: false,
			screen:   screen.CodexScreen{View: screen.CodexComposer, Draft: testGoalLong, Working: true, TabToQueue: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTestRollout(t)
			var sentKeys [][]string
			_, _, cleared, err := confirmGoalSubmission(
				context.Background(),
				"orca:t1:l1",
				testGoalLong,
				tc.preEmpty,
				0,
				true,
				GoalActionSubmitEnter,
				func() (bool, *proto.GoalInfo) { return false, nil },
				func() (bool, *proto.GoalInfo) { return false, nil },
				func(context.Context, string) (screen.CodexScreen, error) { return tc.screen, nil },
				func(_ context.Context, _ string, keys ...string) error {
					sentKeys = append(sentKeys, append([]string(nil), keys...))
					return nil
				},
				nil,
				nil,
				func(err error) error { return err },
				60*time.Millisecond,
				5*time.Millisecond,
				nil,
			)
			if err == nil {
				t.Fatal("expected uncertain error, got nil")
			}
			if cleared {
				t.Fatal("must never report cleared without touching composer")
			}
			if len(sentKeys) != 0 {
				t.Fatalf("user draft / non-composer / unverified screen was touched: %v", sentKeys)
			}
			_ = path
		})
	}

	t.Run("user_edits_after_submit_recovery_blocks_clear", func(t *testing.T) {
		var mu sync.Mutex
		cur := screen.CodexScreen{View: screen.CodexComposer, Draft: testGoalShort, Working: true, TabToQueue: true}
		var sentKeys [][]string

		_, _, cleared, err := confirmGoalSubmission(
			context.Background(),
			"orca:t1:l1",
			testGoalShort,
			true,
			0,
			true,
			GoalActionSubmitEnter,
			func() (bool, *proto.GoalInfo) { return false, nil },
			func() (bool, *proto.GoalInfo) { return false, nil },
			func(context.Context, string) (screen.CodexScreen, error) {
				mu.Lock()
				defer mu.Unlock()
				return cur, nil
			},
			func(_ context.Context, _ string, keys ...string) error {
				mu.Lock()
				defer mu.Unlock()
				sentKeys = append(sentKeys, append([]string(nil), keys...))
				// User begins editing the composer right after recovery Tab.
				cur = screen.CodexScreen{View: screen.CodexComposer, Draft: testGoalShort + " plus my own edit", Working: true, TabToQueue: true}
				return nil
			},
			nil,
			nil,
			func(err error) error { return err },
			60*time.Millisecond,
			5*time.Millisecond,
			nil,
		)
		if err == nil || cleared {
			t.Fatalf("cleared=%v err=%v, want cleared=false non-nil err", cleared, err)
		}
		if len(sentKeys) != 1 || !slices.Equal(sentKeys[0], []string{GoalActionSubmitTab}) {
			t.Fatalf("sentKeys = %v, want only initial [tab] and zero clear keys after user edit", sentKeys)
		}
	})

	t.Run("preexisting_draft_refused_by_checkReady_types_nothing", func(t *testing.T) {
		path := writeTestRollout(t)
		prompts := 0
		ports := NewStartPorts(
			nil,
			func(string) string { return path },
			func(string) string { return "0.174.0" },
			[3]int{0, 169, 0},
			func(context.Context, string) error { return errors.New("input_draft") },
			func(context.Context, string) (screen.CodexScreen, error) {
				return screen.CodexScreen{View: screen.CodexComposer, Draft: "user draft"}, nil
			},
			func(context.Context, string, string) error {
				prompts++
				return nil
			},
			func(error) error { return nil },
			func(context.Context, string, string, string, time.Time, bool) (bool, *proto.GoalInfo, bool, error) {
				t.Fatal("confirmSubmitted must not run when checkReady refused")
				return false, nil, false, nil
			},
			func(string, time.Time) *proto.GoalInfo { return nil },
			func(string, string) {},
			func(string, string, *proto.GoalInfo) {},
			50*time.Millisecond,
			5*time.Millisecond,
		)
		out := StartGoal(context.Background(), "sess-1", "orca:t1:l1", testGoalShort, func() {}, ports)
		if prompts != 0 || out.Set() || !out.Fallback() {
			t.Fatalf("prompts=%d out=%+v, want 0 prompts and fallback=true", prompts, out)
		}
	})
}
