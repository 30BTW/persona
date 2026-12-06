//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Why a task's Agent did not start, said by its code (#24265). Paths, machine and launcher names are placeholders.

// The node's words for a sign-in screen, followed by the screen it captured (block characters and all).
const signInScreenFailure = "this machine's Claude Code has not been set up yet: it is showing the sign-in screen, " +
	"run claude once in a terminal there █████████ * ██▄█████▄██ * █████████ * .......█ █ █ █......"

func TestStartWordsRefusalNamesTheNodesUncodedFailures(t *testing.T) {
	for _, c := range []struct {
		text, code, directory string
	}{
		{"directory /home/me/code does not exist", startCodeDirectoryMissing, "/home/me/code"},
		{"directory /Users/me/my code does not exist: an absolute path is required", startCodeDirectoryMissing, "/Users/me/my code"},
		{signInScreenFailure, proto.CodeClaudeNotLoggedIn, ""},
		{"claude did not start within 3m0s: the tab's shell had not run it yet (is the machine busy?)", "", ""},
		{"the working directory does not exist on box", "", ""},
	} {
		code, args := startWordsRefusal(c.text)
		if code != c.code || args["directory"] != c.directory {
			t.Errorf("%q: code %q args %v, want %q directory %q", c.text, code, args, c.code, c.directory)
		}
	}
}

// The hub's sentence names what to do and never carries the screen the node captured.
func TestStartWordsTextSaysWhatToDoWithoutTheScreen(t *testing.T) {
	for _, c := range []struct {
		lang i18n.Lang
		text string
		want string
	}{
		{"en", "directory /home/me/code does not exist",
			"The folder /home/me/code isn’t on box, so the agent didn’t start. Start it again in a folder that exists there, or on another computer."},
		{"zh-Hans", "directory /home/me/code does not exist",
			"box 上没有文件夹 /home/me/code，Agent 没有启动。换一个那台电脑上有的文件夹，或者换一台电脑再启动。"}, // i18n-ignore: the zh-Hans catalog's sentence
		{"en", signInScreenFailure,
			"The Claude Code profile “work” isn’t signed in on box, so the agent didn’t start. In a terminal on box, run `claude auth login` for that profile, then start the agent again."},
	} {
		got := startWordsText(c.lang, "box", "work", c.text)
		if got != c.want {
			t.Errorf("%s %q:\n got %q\nwant %q", c.lang, c.text, got, c.want)
		}
		if strings.ContainsAny(got, "█▄") {
			t.Errorf("%s: the captured screen reached the sentence: %q", c.lang, got)
		}
	}
	if got := startWordsText("en", "box", "work", "the disk is full"); got != "" {
		t.Fatalf("words that name no code get no sentence: %q", got)
	}
}

// The queued start's give-up sentence says its wait for people, in every language (never Go's "30m0s").
func TestQueuedStartGiveUpSaysItsWaitInWords(t *testing.T) {
	waits := []struct {
		lang i18n.Lang
		d    time.Duration
		want string
	}{
		{"en", 30 * time.Minute, "30 minutes"},
		{"en", time.Minute, "1 minute"},
		{"en", 20 * time.Second, "1 minute"},
		{"en", time.Hour, "1 hour"},
		{"en", 2 * time.Hour, "2 hours"},
		{"en", 90 * time.Minute, "1 hour 30 minutes"},
		{"zh-Hans", 30 * time.Minute, "30 分钟"},      // i18n-ignore: the zh-Hans catalog's words
		{"zh-Hans", 90 * time.Minute, "1 小时 30 分钟"}, // i18n-ignore: the zh-Hans catalog's words
		{"ja", 30 * time.Minute, "30 分"},            // i18n-ignore: the ja catalog's words
		{"ja", 2 * time.Hour, "2 時間"},               // i18n-ignore: the ja catalog's words
	}
	for _, c := range waits {
		if got := queueWaitWords(c.lang, c.d); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.lang, c.d, got, c.want)
		}
	}
	for lang, want := range map[i18n.Lang]string{
		"en":      "Still queued after 30 minutes of waiting, so the start is given up. Last reason: box is busy.",
		"zh-Hans": "排队等待超过 30 分钟 仍未启动，放弃本次启动。最后一次原因：box is busy.",    // i18n-ignore: the zh-Hans catalog's sentence
		"ja":      "30 分 待っても開始できなかったため、開始を中止します。最後の理由：box is busy.", // i18n-ignore: the ja catalog's sentence
	} {
		got := i18n.T(lang, "assistant-tasks.admission_queue_timeout", i18n.Args{
			"limit": queueWaitWords(lang, admissionQueueMaxWait), "reason": "box is busy."})
		if got != want {
			t.Errorf("%s:\n got %q\nwant %q", lang, got, want)
		}
	}
}

// A start into a missing directory is coded, its to-do says the hub's sentence, and the task page's card offers no
// Retry; a launcher the terminal cannot run offers none either, only another launcher; a failure Retry may get past
// offers it.
func TestTaskStartFailureSaysItsCodeAndWhetherRetryHelps(t *testing.T) {
	ctx := context.Background()
	s, f := launcherRetryHub(t)
	todo, p := failOnWork(t, s, f, errors.New("directory /code/app does not exist"))
	if p.Tasks[0].ErrorCode != startCodeDirectoryMissing || p.Tasks[0].ErrorArgs["directory"] != "/code/app" {
		t.Fatalf("plan task code %q args %v", p.Tasks[0].ErrorCode, p.Tasks[0].ErrorArgs)
	}
	if want := i18n.T(s.lang(ctx), "assistant-tasks.start_directory_missing", i18n.Args{"directory": "/code/app", "machine": "box"}); todo.StartError != want {
		t.Fatalf("start_error %q, want the hub's sentence %q", todo.StartError, want)
	}
	failure, retryWith := s.taskStartFailureOf(ctx, todo)
	if failure == nil || failure.Code != startCodeDirectoryMissing || failure.Args["directory"] != "/code/app" ||
		failure.Machine != "box" || failure.Retry || len(retryWith) != 0 {
		t.Fatalf("missing directory: %+v, retry_with %v", failure, retryWith)
	}

	s, f = launcherRetryHub(t)
	todo, _ = failOnWork(t, s, f, terminalRefusal(proto.CodeLauncherMissing, "work"))
	failure, retryWith = s.taskStartFailureOf(ctx, todo)
	if failure == nil || failure.Code != proto.CodeLauncherMissing || failure.Retry || !slices.Equal(retryWith, []string{"claude", "work2"}) {
		t.Fatalf("launcher missing: %+v, retry_with %v", failure, retryWith)
	}
	target, _ := json.Marshal(map[string]string{"id": todo.ID})
	result, err := s.toolTaskGet(ctx, target)
	if err != nil || !strings.Contains(result, `"start_failure":{"code":"launcher_missing"`) || !strings.Contains(result, `"retry":false`) {
		t.Fatalf("task_get = %s, %v", result, err)
	}

	s, f = launcherRetryHub(t)
	todo, _ = failOnWork(t, s, f, errors.New("the disk is full"))
	failure, _ = s.taskStartFailureOf(ctx, todo)
	if failure == nil || failure.Code != "" || !failure.Retry {
		t.Fatalf("a failure Retry may get past: %+v", failure)
	}

	// A to-do written before the hub coded these words: its raw text still names the code, and Retry stays off.
	old := todo
	old.StartError = signInScreenFailure
	if failure, _ = s.taskStartFailureOf(ctx, old); failure == nil || failure.Code != proto.CodeClaudeNotLoggedIn || failure.Retry {
		t.Fatalf("an older sign-in screen failure: %+v", failure)
	}
	// A cancelled one keeps its reason, without Retry.
	cancelled := todo
	now := time.Now()
	cancelled.CancelledAt = &now
	if failure, _ = s.taskStartFailureOf(ctx, cancelled); failure == nil || failure.Retry {
		t.Fatalf("a cancelled failed start offers Retry: %+v", failure)
	}
	if failure, _ = s.taskStartFailureOf(ctx, Todo{ID: "todo_x"}); failure != nil {
		t.Fatalf("a task with no start_error has a start failure: %+v", failure)
	}
}
