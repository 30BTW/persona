package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWindowsSeedRejectsUnsupportedEffortBeforeStart(t *testing.T) {
	cli, seen := windowsDesktopSeedCLI(t, "codex-models")
	for _, model := range []string{"gpt-x", "gpt-plain", "missing"} {
		thread, err := seedCodexAppWithSettings(t.Context(), cli, t.TempDir(), t.TempDir(), "test", "", model, "high")
		if err == nil || thread != "" {
			t.Fatalf("%s: created %q with unsupported effort: %v", model, thread, err)
		}
		var pages int
		for _, call := range readWindowsDesktopSeed(t, seen).Calls {
			switch call["method"] {
			case "model/list":
				pages++
			case "thread/start", "thread/settings/update", "thread/queue/add":
				t.Fatalf("%s: unexpected %v", model, call)
			}
		}
		if pages != 2 {
			t.Fatalf("%s: read %d model pages", model, pages)
		}
	}
}

func TestWindowsSeedRetryWithoutFollower(t *testing.T) {
	for _, failure := range []string{"name", "update", "readback"} {
		t.Run(failure, func(t *testing.T) {
			noFakeCodexBus(t)
			cli, _ := windowsDesktopSeedCLI(t, "codex-models")
			trace := filepath.Join(t.TempDir(), "calls")
			t.Setenv("PERSONA_TEST_SEED_TRACE", trace)
			count := func(method string, want int) {
				t.Helper()
				b, err := os.ReadFile(trace)
				if err != nil || strings.Count(string(b), method+"\n") != want {
					t.Fatalf("want %d %s, got %s (%v)", want, method, b, err)
				}
			}
			n, _ := testNode(t)
			n.home, n.dir = t.TempDir(), t.TempDir()
			t.Setenv("USERPROFILE", n.home)
			t.Setenv("CODEX_HOME", filepath.Join(n.home, ".codex"))
			n.codices = newCodexRegistry()
			home, dir := n.codexHome(), t.TempDir()
			n.configureCodex(proto.CodexConfig{LegacyHome: home})
			oldCLI := codexDesktopQueueCLI
			t.Cleanup(func() { codexDesktopQueueCLI = oldCLI })
			codexDesktopQueueCLI = func(h string) string {
				if h != home {
					return ""
				}
				return cli
			}
			openCodexThread = func(thread string) error {
				if thread != desktopSeedThread {
					t.Fatalf("opened %q", thread)
				}
				return nil
			}
			writeCodexApp(t, home, dir, codexAppSchema+codexAppRow(desktopSeedThread, "", dir, "test", time.Now(), 0, codexAppClient)+
				"ALTER TABLE threads ADD COLUMN model TEXT; ALTER TABLE threads ADD COLUMN reasoning_effort TEXT;")
			if failure == "update" {
				t.Setenv("PERSONA_TEST_FAIL_UPDATE", "1")
			} else if failure == "name" {
				t.Setenv("PERSONA_TEST_FAIL_NAME", "1")
			}
			s, err := n.newCodexAppChat(t.Context(), runtimeStartParams{
				Launcher: codexAppLauncher, Cwd: dir, Prompt: "hello", Model: "gpt-x", Effort: "low",
			}, "")
			if s == nil || err == nil {
				t.Fatalf("expected a recoverable creation error: %v, %v", s, err)
			}
			checkDesktopCreationError(t, err, s.SessionID)
			count("thread/queue/add", 0)
			saved, _ := n.state.get(s.SessionID)
			data, err := json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			var restored sessionState
			if err := json.Unmarshal(data, &restored); err != nil {
				t.Fatal(err)
			}
			n.state = newState()
			n.state.merge(map[string]sessionState{s.SessionID: restored})
			retry := func() error { return n.send(t.Context(), s.SessionID, "hello", nil, sendOpts{}) }
			if failure == "update" {
				t.Setenv("PERSONA_TEST_FAIL_UPDATE", "")
				t.Setenv("PERSONA_TEST_HAS_TURN", "1")
				if err := retry(); err == nil {
					t.Fatal("modified an existing chat")
				}
				count("thread/resume", 0)
				t.Setenv("PERSONA_TEST_HAS_TURN", "")
			} else if failure == "name" {
				count("thread/read", 1)
				t.Setenv("PERSONA_TEST_FAIL_NAME", "")
				t.Setenv("PERSONA_TEST_HAS_QUEUE", "1")
				if err := retry(); err == nil {
					t.Fatal("modified a queued chat")
				}
				count("thread/resume", 0)
				t.Setenv("PERSONA_TEST_HAS_QUEUE", "")
			}
			if err := retry(); err == nil {
				t.Fatal("sent before the database confirmed settings")
			}
			count("thread/queue/add", 0)
			if failure == "update" {
				count("thread/resume", 1)
				count("thread/settings/update", 2)
			} else if failure == "name" {
				count("thread/resume", 1)
				count("thread/settings/update", 1)
			} else {
				count("thread/resume", 0)
				count("thread/settings/update", 1)
			}
			sqliteWrite(t, codexAppDBPath(home), "UPDATE threads SET model='gpt-x', reasoning_effort='low';")
			if err := retry(); err != nil {
				t.Fatal(err)
			}
			count("thread/start", 1)
			count("thread/queue/add", 1)
			if got, _ := n.state.get(s.SessionID); got.DesktopSeedRetry || got.DesktopPendingModel != "" || got.DesktopPendingEffort != "" {
				t.Fatal("verified settings still pending")
			}
		})
	}
}
