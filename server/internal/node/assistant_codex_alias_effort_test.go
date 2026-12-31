//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The model menu advertises Codex's native levels for a custom launcher. Both a first message's explicit effort and
// an effort from Model Settings must reach turn/start unchanged; the launcher's spelling must not make it Claude.
func TestCodexAssistantAliasDeliversNativeEffort(t *testing.T) {
	for _, tc := range []struct {
		name, explicit, configured string
	}{
		{"explicit ultra", "ultra", "ultra"},
		{"explicit minimal", "minimal", "minimal"},
		{"configured ultra", "", "ultra"},
		{"configured minimal", "", "minimal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			probedLaunchers(t, map[string]string{"cx_test": "codex"})
			withFakeHub(t, n)
			cwd := t.TempDir()
			execution := modelExecution{Effort: tc.configured, UseEffort: true, Fingerprint: "configured-effort"}
			p, c, f := newFakeCodex(t, n, cwd, startedToRun(n, execution))
			f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread}, "model": "example"}
			f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
			if err := n.openAssistantCodex(context.Background(), c, "", cwd, false); err != nil {
				t.Fatal(err)
			}
			n.processes.KeepSpare(p)
			id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "cx_test", text: "hello", mode: proto.ModeBypass, effort: tc.explicit},
				execution)
			if err != nil || id != testThread {
				t.Fatalf("start: id %q err %v", id, err)
			}
			turns := f.sent("turn/start")
			if len(turns) != 1 {
				t.Fatalf("turn/start calls: %d", len(turns))
			}
			var turn map[string]any
			if err := json.Unmarshal(turns[0].Params, &turn); err != nil {
				t.Fatal(err)
			}
			if turn["effort"] != tc.configured {
				t.Fatalf("native effort = %v, want %q", turn["effort"], tc.configured)
			}

			if err := f.push(map[string]any{"method": "turn/completed", "params": map[string]any{
				"threadId": testThread, "turn": map[string]any{"id": "turn-1", "status": "completed"},
			}}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "first turn completed", func() bool {
				return !p.Turning() && c.Turn() == ""
			})
			// A follow-up inherits both the custom launcher and effort from the saved conversation.
			if id, err := n.admitAssistant(context.Background(), assistantMessage{id: testThread, cwd: cwd, text: "Continue"}); err != nil || id != testThread {
				t.Fatalf("follow-up: id %q err %v", id, err)
			}
			turns = f.sent("turn/start")
			if len(turns) != 2 {
				t.Fatalf("follow-up turn/start calls: %d", len(turns))
			}
			if err := json.Unmarshal(turns[1].Params, &turn); err != nil {
				t.Fatal(err)
			}
			if turn["effort"] != tc.configured || len(f.sent("thread/start")) != 1 {
				t.Fatalf("follow-up lost the native effort or restarted the thread: %v", turn)
			}
		})
	}
}

func TestAssistantAliasEffortValidationKeepsAgentBoundaries(t *testing.T) {
	n := codexTestNode(t)
	probedLaunchers(t, map[string]string{"coding-gateway": "codex", "chat-gateway": "claude"})
	for _, tc := range []struct {
		launcher, mode, effort, errorText string
	}{
		{"coding-gateway", "", "ultra", ""},
		{"coding-gateway", "", "minimal", ""},
		{"chat-gateway", "", "ultra", "unknown effort level"},
		{"chat-gateway", "", "minimal", "unknown effort level"},
		{"coding-gateway", "", "made-up", "unknown effort level"},
		{"coding-gateway", "made-up", "ultra", "unknown permission mode"},
		{"chat-gateway", "plan", "max", ""},
	} {
		err := n.validAssistantModes(context.Background(), tc.launcher, tc.mode, tc.effort)
		if tc.errorText == "" && err != nil || tc.errorText != "" && (err == nil || !strings.Contains(err.Error(), tc.errorText)) {
			t.Errorf("%s/%s/%s: %v, want %q", tc.launcher, tc.mode, tc.effort, err, tc.errorText)
		}
	}
}

func TestCodexAssistantAliasColdSpawnAndWarmAcceptUltra(t *testing.T) {
	for _, warm := range []bool{false, true} {
		t.Run(map[bool]string{false: "cold spawn", true: "warm spawn"}[warm], func(t *testing.T) {
			fakeCodexHome(t, testThread)
			for _, rc := range []string{".zshrc", ".bashrc"} {
				writeFile(t, filepath.Join(os.Getenv("HOME"), rc), "cx_test() { command codex \"$@\"; }\n")
			}
			n := codexTestNode(t)
			probedLaunchers(t, map[string]string{"cx_test": "codex"})
			withFakeHub(t, n)
			cwd := t.TempDir()
			execution := modelExecution{Effort: "ultra", UseEffort: true, Fingerprint: "configured-effort"}
			var p *nodeassistant.Process
			var err error
			if warm {
				err = n.assistantWarm(cwd, "cx_test", execution)
				n.mu.Lock()
				p = n.processes.Spare()
				n.mu.Unlock()
			} else {
				p, err = n.spawnCodex(cwd, "cx_test", false, proto.ModeBypass, execution)
			}
			if err != nil || p == nil {
				t.Fatalf("spawn: %v, process %v", err, p != nil)
			}
			t.Cleanup(p.Stop)
			if p.StartedWith().Agent != "codex" || nowOf(p).Model.Effort != "ultra" || p.ID() != testThread {
				t.Fatalf("native process: agent=%q effort=%q id=%q", p.StartedWith().Agent, nowOf(p).Model.Effort, p.ID())
			}
		})
	}
}

func TestAssistantSpawnsKeepModelAndAgentValidation(t *testing.T) {
	n := codexTestNode(t)
	if err := n.assistantWarm(t.TempDir(), "invalid;launcher", modelExecution{Effort: "ultra"}); err == nil || !strings.Contains(err.Error(), "invalid launcher") {
		t.Fatalf("warmup must validate the launcher name before probing its kind: %v", err)
	}
	if _, err := n.spawnCodex(t.TempDir(), "coding-gateway", false, "", modelExecution{Model: "not a model", Effort: "ultra"}); err == nil || err.Error() != "invalid model" {
		t.Fatalf("invalid Codex model: %v", err)
	}
	// A call already dispatched to Claude must not acquire Codex-only levels from the command's spelling.
	if _, err := n.spawnClaude("", t.TempDir(), "codex", false, false, modelExecution{Effort: "ultra"}); err == nil || !strings.Contains(err.Error(), "unknown effort level") {
		t.Fatalf("Claude spawn accepted Codex-only effort: %v", err)
	}
}

func TestCodexAssistantSetModesAcceptsMinimalAndUltra(t *testing.T) {
	n := codexTestNode(t)
	probedLaunchers(t, map[string]string{"cx_test": "codex", "chat-gateway": "claude"})
	withFakeHub(t, n)
	cwd := filepath.Join(n.dir, "assistant")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	execution := modelExecution{Effort: "high", UseEffort: true, Fingerprint: "configured-effort"}
	p, c, f := newFakeCodex(t, n, cwd, startedToRun(n, execution))
	f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread}, "model": "example"}
	f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
	if err := n.openAssistantCodex(context.Background(), c, "", cwd, false); err != nil {
		t.Fatal(err)
	}
	n.processes.KeepSpare(p)
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "cx_test", text: "hello", mode: proto.ModeBypass, effort: "high"}, execution)
	if err != nil || id != testThread {
		t.Fatalf("start: id %q err %v", id, err)
	}
	finishTurn := func(turnID string) {
		t.Helper()
		if err := f.push(map[string]any{"method": "turn/completed", "params": map[string]any{
			"threadId": testThread, "turn": map[string]any{"id": turnID, "status": "completed"},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, turnID+" completed", func() bool {
			return !p.Turning() && c.Turn() == ""
		})
	}
	finishTurn("turn-1")

	for i, want := range []string{"ultra", "minimal"} {
		if err := n.setModes(context.Background(), testThread, "", want); err != nil {
			t.Fatalf("setModes(%q): %v", want, err)
		}
		if st, _ := recordtest.Get(n.state, testThread); st.AppEffort != want || st.ModelEffort != want {
			t.Fatalf("after setModes(%q): AppEffort=%q ModelEffort=%q", want, st.AppEffort, st.ModelEffort)
		}
		turnID := "turn-" + string(rune('2'+i))
		f.mu.Lock()
		f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}}
		f.mu.Unlock()
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: testThread, cwd: cwd, text: "next " + want}); err != nil {
			t.Fatalf("follow-up %q: %v", want, err)
		}
		turns := f.sent("turn/start")
		var turn map[string]any
		if err := json.Unmarshal(turns[len(turns)-1].Params, &turn); err != nil {
			t.Fatal(err)
		}
		if turn["effort"] != want {
			t.Fatalf("turn/start effort after setModes(%q) = %v, want %q", want, turn["effort"], want)
		}
		finishTurn(turnID)
	}

	if err := n.setModes(context.Background(), testThread, "", "made-up"); err == nil || refusalCode(err) != "bad_request" {
		t.Fatalf("unknown effort on Codex assistant: %v, want bad_request", err)
	}

	// Non-Codex assistant must keep rejecting Codex-only levels with bad_request.
	claudeID := "22222222-3333-4444-8555-666666666666"
	recordtest.Put(n.state, claudeID, recordtest.Row{Launcher: "chat-gateway", Cwd: cwd, OriginKnown: true, RuntimeAssistant: true})
	for _, level := range []string{"ultra", "minimal"} {
		if err := n.setModes(context.Background(), claudeID, "", level); err == nil || refusalCode(err) != "bad_request" {
			t.Fatalf("non-Codex assistant accepted %q: %v, want bad_request", level, err)
		}
	}
}

func TestStoppedAssistantSetModesUpdatesModelEffort(t *testing.T) {
	n := codexTestNode(t)
	probedLaunchers(t, map[string]string{"cx_test": "codex"})
	cwd := filepath.Join(n.dir, "assistant")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}

	codexID := "c0de-1111-2222-4333-8444-555555555555"
	recordtest.Put(n.state, codexID, recordtest.Row{
		Launcher:         "cx_test",
		Cwd:              cwd,
		Model:            "example",
		ModelEffort:      "low",
		ModelFingerprint: "fp-codex",
		AppEffort:        "low",
		OriginKnown:      true,
	})
	if err := n.setModes(context.Background(), codexID, "", "ultra"); err != nil {
		t.Fatalf("stopped Codex assistant setModes(ultra): %v", err)
	}
	if st, _ := recordtest.Get(n.state, codexID); st.AppEffort != "ultra" || st.ModelEffort != "ultra" {
		t.Fatalf("stopped Codex assistant after setModes(ultra): AppEffort=%q ModelEffort=%q", st.AppEffort, st.ModelEffort)
	}

	claudeID := "33333333-4444-4555-8666-777777777777"
	recordtest.Put(n.state, claudeID, recordtest.Row{
		Launcher:         "claude",
		Cwd:              cwd,
		Model:            "opus",
		ModelEffort:      "low",
		ModelFingerprint: "fp-claude",
		AppEffort:        "low",
		OriginKnown:      true,
		RuntimeAssistant: true,
	})
	if err := n.setModes(context.Background(), claudeID, "", "high"); err != nil {
		t.Fatalf("stopped Claude assistant setModes(high): %v", err)
	}
	if st, _ := recordtest.Get(n.state, claudeID); st.AppEffort != "high" || st.ModelEffort != "high" {
		t.Fatalf("stopped Claude assistant after setModes(high): AppEffort=%q ModelEffort=%q", st.AppEffort, st.ModelEffort)
	}
}
