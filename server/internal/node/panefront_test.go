package node

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// The process tables below are what a real Windows 11 machine showed under a herdr 0.9.5 pane (#9854): Git Bash's
// bin\bash.exe starts usr\bin\bash.exe, which forks once more before it runs a Windows program.

func TestFrontBelow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		procs map[int]proc
		want  []string
		ok    bool
	}{
		{"the shell alone", map[int]proc{10: {ppid: 1, cmd: "powershell.exe"}, 99: {ppid: 1, cmd: "explorer.exe"}}, nil, true},
		{"Git Bash in Windows PowerShell", map[int]proc{
			10: {ppid: 1, cmd: "powershell.exe"}, 11: {ppid: 10, cmd: "bash.exe"}, 12: {ppid: 11, cmd: "bash.exe"},
		}, []string{"bash.exe", "bash.exe"}, true},
		{"pwsh in Git Bash", map[int]proc{
			10: {ppid: 1, cmd: "bash.exe"}, 11: {ppid: 10, cmd: "bash.exe"}, 12: {ppid: 11, cmd: "bash.exe"}, 13: {ppid: 12, cmd: "pwsh.exe"},
		}, []string{"bash.exe", "bash.exe", "pwsh.exe"}, true},
		{"a program in front", map[int]proc{10: {ppid: 1, cmd: "pwsh.exe"}, 30: {ppid: 10, cmd: "PING.EXE"}}, []string{"PING.EXE"}, true},
		{"two children of the shell", map[int]proc{
			10: {ppid: 1, cmd: "pwsh.exe"}, 31: {ppid: 10, cmd: "bash.exe"}, 32: {ppid: 10, cmd: "node.exe"},
		}, nil, false},
		{"two children further down", map[int]proc{
			10: {ppid: 1, cmd: "powershell.exe"}, 11: {ppid: 10, cmd: "bash.exe"}, 12: {ppid: 11, cmd: "bash.exe"}, 13: {ppid: 11, cmd: "sleep.exe"},
		}, nil, false},
		{"a process that names itself its parent", map[int]proc{10: {ppid: 1, cmd: "pwsh.exe"}, 40: {ppid: 40, cmd: "x.exe"}}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := frontBelow(tc.procs, 10)
			if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("frontBelow = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestWindowsPromptShell(t *testing.T) {
	for name, want := range map[string]bool{
		`C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`: true, "POWERSHELL.EXE": true, "powershell": true,
		`C:\Users\u\pwsh7\pwsh.exe`: true, "pwsh": true, "C:/Program Files/Git/bin/bash.exe": true, "bash.exe": true, "-bash": true,
		"cmd.exe": false, `C:\WINDOWS\system32\cmd.exe`: false, "PING.EXE": false, "claude.exe": false, "node.exe": false, "": false,
	} {
		if got := windowsPromptShell(name); got != want {
			t.Errorf("windowsPromptShell(%q) = %t, want %t", name, got, want)
		}
	}
}

// withWindowsHerdrFront puts the Windows build's Run Agent Here reading in place on any OS.
func withWindowsHerdrFront(t *testing.T) {
	t.Helper()
	withWindowsAdoptedPanes(t)
	old := windowsHerdrFront
	windowsHerdrFront = true
	t.Cleanup(func() { windowsHerdrFront = old })
}

// runHereOn is Run Agent Here (runAgentInPane) in pane w1:p2 of a fake herdr that names fg in front of it, on a
// machine whose process table is procs (nil: the table is not to be read). It returns what was typed into the pane,
// the start files the node had written when it typed, and the start's error.
func runHereOn(t *testing.T, fg []any, procs map[int]proc) (inputs, files []string, err error) {
	t.Helper()
	n, f, home := actionNode(t)
	n.hosts.Get(host.Herdr).(*herdrHost).listProcs = func(context.Context) (map[int]proc, error) {
		if procs == nil {
			t.Error("read the process table")
		}
		return procs, nil
	}
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"shell_pid": 100, "foreground_processes": fg}})
	f.reply("agent.prompt", map[string]any{})
	var mu sync.Mutex
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" {
			return
		}
		// Whatever was typed, the agent comes up, so a start that typed the wrong line fails below instead of waiting
		// for an agent that never comes.
		left, _ := filepath.Glob(filepath.Join(n.dir, startScriptPrefix+"*"))
		mu.Lock()
		for _, path := range left {
			if b, err := os.ReadFile(path); err == nil {
				files = append(files, string(b))
			}
		}
		mu.Unlock()
		f.reply("session.snapshot", snapshot(nil, nil, []any{
			agentOf(cursorAgent, "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, cursorAgent),
		}, nil))
	})
	_, err = n.runAgentInPane(context.Background(), "w1:p2", cursorAgent)
	for _, c := range f.calls() {
		if c.Method == "pane.send_input" {
			inputs = append(inputs, str(c.Params["text"]))
		}
	}
	closesNothing(t, f)
	mu.Lock()
	defer mu.Unlock()
	return inputs, files, err
}

func shellProc(pid int, argv0 string) map[string]any {
	return map[string]any{"pid": pid, "name": filepath.Base(strings.ReplaceAll(argv0, `\`, "/")), "argv0": argv0}
}

// Run Agent Here in a herdr pane on Windows reads what runs inside the pane's shell from the machine's processes:
// the innermost shell chooses the line, a program in front or two children refuse the start before anything is typed,
// and Windows PowerShell's own name passes the shell-prompt check.
func TestWindowsRunAgentHereReadsBelowHerdrsShell(t *testing.T) {
	withWindowsHerdrFront(t)
	withPowerShellTestBash(t)
	const (
		ps51 = `C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`
		pwsh = `C:\Users\u\pwsh7\pwsh.exe`
		bash = `C:/Program Files/Git/bin/bash.exe`
	)
	handoff := "& " + powerShellQuote(powerShellTestBash) + " -ic '. $''"
	gitBash := map[int]proc{100: {ppid: 1, cmd: "bash.exe"}, 101: {ppid: 100, cmd: "bash.exe"}}
	// What main types into a plain Git Bash pane: the command itself, as herdr names it with its Windows path.
	plain, _, err := runHereOn(t, []any{shellProc(100, bash)}, gitBash)
	if err != nil || len(plain) != 1 || strings.HasPrefix(plain[0], "& ") || !strings.Contains(plain[0], cursorAgent) {
		t.Fatalf("plain Git Bash pane: typed %q, %v", plain, err)
	}
	for _, tc := range []struct {
		name  string
		shell string
		procs map[int]proc
		want  string // "handoff", "bash" (the plain Git Bash pane's bytes), or the refusal's code
	}{
		{"Windows PowerShell", ps51, map[int]proc{100: {ppid: 1, cmd: "powershell.exe"}}, "handoff"},
		{"PowerShell 7", pwsh, map[int]proc{100: {ppid: 1, cmd: "pwsh.exe"}}, "handoff"},
		{"Git Bash in Windows PowerShell", ps51, map[int]proc{
			100: {ppid: 1, cmd: "powershell.exe"}, 101: {ppid: 100, cmd: "bash.exe"}, 102: {ppid: 101, cmd: "bash.exe"},
		}, "bash"},
		{"Git Bash in PowerShell 7", pwsh, map[int]proc{
			100: {ppid: 1, cmd: "pwsh.exe"}, 101: {ppid: 100, cmd: "bash.exe"}, 102: {ppid: 101, cmd: "bash.exe"},
		}, "bash"},
		{"Windows PowerShell in Git Bash", bash, map[int]proc{
			100: {ppid: 1, cmd: "bash.exe"}, 101: {ppid: 100, cmd: "bash.exe"}, 102: {ppid: 101, cmd: "bash.exe"}, 103: {ppid: 102, cmd: "powershell.exe"},
		}, "handoff"},
		{"PowerShell 7 in Git Bash", bash, map[int]proc{
			100: {ppid: 1, cmd: "bash.exe"}, 101: {ppid: 100, cmd: "bash.exe"}, 102: {ppid: 101, cmd: "bash.exe"}, 103: {ppid: 102, cmd: "pwsh.exe"},
		}, "handoff"},
		{"a program in front of PowerShell", pwsh, map[int]proc{100: {ppid: 1, cmd: "pwsh.exe"}, 104: {ppid: 100, cmd: "PING.EXE"}}, "pane_not_at_prompt"},
		{"two programs under the shell", ps51, map[int]proc{
			100: {ppid: 1, cmd: "powershell.exe"}, 105: {ppid: 100, cmd: "bash.exe"}, 106: {ppid: 100, cmd: "node.exe"},
		}, "pane_foreground_unknown"},
		{"cmd.exe", `C:\WINDOWS\system32\cmd.exe`, map[int]proc{100: {ppid: 1, cmd: "cmd.exe"}}, "pane_not_at_prompt"},
		{"a shell this machine no longer runs", ps51, map[int]proc{7: {ppid: 1, cmd: "explorer.exe"}}, "handoff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs, files, err := runHereOn(t, []any{shellProc(100, tc.shell)}, tc.procs)
			switch tc.want {
			case "handoff":
				if err != nil {
					t.Fatal(err)
				}
				if len(inputs) != 1 || !strings.HasPrefix(inputs[0], handoff) || strings.Contains(inputs[0], cursorAgent) {
					t.Fatalf("typed %q, want only the Git Bash handoff", inputs)
				}
				if len(files) != 1 || !strings.Contains(files[0], agentMarkEnv+" "+cursorAgent) {
					t.Fatalf("start files = %q, want the POSIX command a new PowerShell pane gets", files)
				}
			case "bash":
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(inputs, plain) || len(files) != 0 {
					t.Fatalf("typed %q (start files %q), want the plain Git Bash pane's %q", inputs, files, plain)
				}
			default:
				if rpcCode(err) != tc.want {
					t.Fatalf("error %v, want %s", err, tc.want)
				}
				if len(inputs) != 0 || len(files) != 0 {
					t.Fatalf("typed %q (start files %q) into a pane it refused", inputs, files)
				}
			}
		})
	}
}

// Off Windows, Run Agent Here keeps herdr's answer and the shared shellProgram: the process table is not read, and a
// Windows PowerShell name is no shell at a prompt, as before.
func TestRunAgentHereOffWindowsReadsHerdrOnly(t *testing.T) {
	old := windowsHerdrFront
	windowsHerdrFront = false
	t.Cleanup(func() { windowsHerdrFront = old })
	inputs, _, err := runHereOn(t, []any{shellProc(100, `C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`)}, nil)
	if rpcCode(err) != "pane_not_at_prompt" || len(inputs) != 0 {
		t.Fatalf("typed %q, error %v; want main's refusal", inputs, err)
	}
}
