package codexhooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRollbackCleanupRecognizesCompatibleLauncher(t *testing.T) {
	command := `exec '/home/u/.persona/bin/codex-hook/personad' codex-hook --persona-home '/home/u/.persona'`
	raw, err := MarshalPlain(Handler{Command: command, Type: "command"})
	if err != nil {
		t.Fatal(err)
	}
	words := shellWords(command)
	if len(words) < 2 || words[0] != "exec" || !Binary(words[1]) {
		t.Fatalf("N-1 would not recognize %v", words)
	}
	groups := []json.RawMessage{json.RawMessage(`{"hooks":[` + string(raw) + `]}`)}
	kept := slices.DeleteFunc([]json.RawMessage{raw}, func(h json.RawMessage) bool {
		var hook struct{ Command string }
		if json.Unmarshal(h, &hook) != nil {
			return false
		}
		w := shellWords(hook.Command)
		if len(w) > 0 && w[0] == "exec" {
			w = w[1:]
		}
		return len(w) >= 2 && Binary(w[0]) && w[1] == Command
	})
	if len(kept) != 0 {
		t.Fatalf("N-1 rollback would retain the launcher: %s", kept)
	}
	clean := ReplaceHookGroups(groups, json.RawMessage(`{"hooks":[]}`))
	if len(clean) != 1 {
		t.Fatalf("replacement groups = %d, want one canonical group", len(clean))
	}
}

func TestIsPersonaHookRecognizesStableLauncher(t *testing.T) {
	for _, command := range []string{
		`exec '/home/u/.persona/bin/persona-codex-hook' codex-hook --persona-home '/home/u/.persona'`,
		`"C:\Users\用户\.persona\bin\persona-codex-hook.cmd" codex-hook --persona-home "C:\Users\用户\.persona"`,
	} {
		raw, err := json.Marshal(struct {
			Command string `json:"command"`
		}{Command: command})
		if err != nil {
			t.Fatal(err)
		}
		if !IsPersonaHook(raw) {
			t.Errorf("Persona launcher was not recognized: %s", command)
		}
	}
}

func TestCodexHookInstallKeepsUserHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	const user = `{"command":"user-hook --tag codex-hook","type":"command","future":{"n":9007199254740993}}`
	const original = `{
		"future":{"n":9007199254740993},
		"hooks":{
			"PermissionRequest":[{"matcher":"Bash","future":true,"hooks":[` + user + `,
				{"command":"\"C:\\Program Files\\Persona\\persona-node.exe\" codex-hook","async":false}]}],
			"SessionStart":[{"hooks":[{"command":"exec '/old directory/bin/personad' codex-hook","async":false}]},{"hooks":[` + user + `]}],
			"SessionEnd":[{"hooks":[{"command":"/old/personad hook --persona-home '/old directory' --codex"}]}]
		}}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	const command = `exec '/new directory/bin/persona-codex-hook' codex-hook`
	if changed, err := InstallHooks(path, command); err != nil || !changed {
		t.Fatalf("initial install = %v, %v", changed, err)
	}
	before, _ := os.Stat(path)
	old := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	bodyBefore, _ := os.ReadFile(path)
	backupsBefore, _ := filepath.Glob(path + ".persona-bak-*")
	if changed, err := InstallHooks(path, command); err != nil || changed {
		t.Fatalf("repeat install = %v, %v", changed, err)
	}
	after, _ := os.Stat(path)
	bodyAfter, _ := os.ReadFile(path)
	backupsAfter, _ := filepath.Glob(path + ".persona-bak-*")
	if !os.SameFile(before, after) || !after.ModTime().Equal(old) || string(bodyBefore) != string(bodyAfter) || len(backupsAfter) != len(backupsBefore) {
		t.Fatalf("identical install rewrote hooks.json: same=%v mtime=%v backups=%d->%d", os.SameFile(before, after), after.ModTime(), len(backupsBefore), len(backupsAfter))
	}
	var file struct {
		Future json.RawMessage
		Hooks  map[string][]struct {
			Matcher string
			Future  bool
			Hooks   []json.RawMessage
		}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &file); err != nil {
		t.Fatal(err)
	}
	perm := file.Hooks["PermissionRequest"]
	if !SameGroups([]json.RawMessage{file.Future}, []json.RawMessage{json.RawMessage(`{"n":9007199254740993}`)}) ||
		len(perm) != 1 || !perm[0].Future || perm[0].Matcher != "Bash" || !SameGroups(perm[0].Hooks, []json.RawMessage{json.RawMessage(user)}) {
		t.Fatalf("user configuration changed: %s", body)
	}
	if _, exists := file.Hooks["SessionEnd"]; exists {
		t.Fatalf("stale Persona event remains: %s", body)
	}
	for event, groups := range file.Hooks {
		timeout := 5
		if event == EventInterrupt {
			timeout = 3
		}
		managed := 0
		for _, group := range groups {
			for _, raw := range group.Hooks {
				if !IsPersonaHook(raw) {
					continue
				}
				managed++
				var handler struct {
					Type, Command string
					Async         bool
					Timeout       int
				}
				if json.Unmarshal(raw, &handler) != nil || handler.Type != "command" ||
					handler.Command != command || !handler.Async || handler.Timeout != timeout {
					t.Fatalf("unexpected %s handler: %s", event, raw)
				}
				if strings.HasSuffix(event, "ToolUse") && group.Matcher != "request_user_input" {
					t.Fatalf("%s matcher = %q", event, group.Matcher)
				}
			}
		}
		if event == "PermissionRequest" && managed != 0 || event != "PermissionRequest" && managed != 1 {
			t.Fatalf("%s has %d Persona hooks", event, managed)
		}
	}
	if len(file.Hooks) != 9 {
		t.Fatalf("unexpected hook events: %s", body)
	}
}

func TestCommandDirReadsEachSystemsQuotes(t *testing.T) {
	for _, tc := range []struct{ goos, command, want string }{
		{"windows", `"\\server\share\.persona\bin\persona-node.exe" codex-hook --persona-home "\\server\share\.persona"`, `\\server\share\.persona`},
		{"windows", `"D:\--persona-home a\bin\persona-node.exe" codex-hook --persona-home "D:\--persona-home a"`, `D:\--persona-home a`},
		{"linux", `exec '/u/--persona-home a/bin/persona-node' codex-hook --persona-home '/u/--persona-home a'`, "/u/--persona-home a"},
	} {
		if got := commandDir(tc.command, tc.goos); got != tc.want {
			t.Errorf("commandDir(%s) = %q, want %q", tc.command, got, tc.want)
		}
	}
}

// hooksTemplate is a user's hooks.json with Persona's complete set. H5 and H3 stand for the handlers with a 5 s and a
// 3 s timeout, CMD for their command and LAUNCHER for the launcher's.
const (
	userHandler   = `{"type":"command","command":"user-hook --tag codex-hook","future":true}`
	userGroups    = `"PermissionRequest":[{"matcher":"Bash","hooks":[` + userHandler + `]}],"SessionStart":[{"hooks":[` + userHandler + `]}`
	hooksTemplate = `{"future":{"n":1},"hooks":{` + userGroups + `,{"hooks":[H5]}],"UserPromptSubmit":[{"hooks":[H5]}],` +
		`"Stop":[{"hooks":[H5]}],"Interrupt":[{"hooks":[H3]}],"SubagentStart":[{"hooks":[H5]}],"SubagentStop":[{"hooks":[H5]}],` +
		`"PreToolUse":[{"matcher":"request_user_input","hooks":[H5]}],"PostToolUse":[{"matcher":"request_user_input","hooks":[H5]}]}}`
)

func fillHooks(template, command, launcher string) string {
	cmd, _ := MarshalPlain(command)
	stable, _ := MarshalPlain(launcher)
	return strings.NewReplacer(
		"H5", `{"async":true,"command":`+string(cmd)+`,"timeout":5,"type":"command"}`,
		"H3", `{"async":true,"command":`+string(cmd)+`,"timeout":3,"type":"command"}`,
		"CMD", string(cmd), "LAUNCHER", string(stable)).Replace(template)
}

// Codex keys hook trust on the command text. Handlers that all run the installed node keep that command, which no
// version changes, and so the owner's trust, also when the set needs a repair (#39963). Any others get the launcher.
func TestInstallHooksKeepsTheInstalledNodeCommand(t *testing.T) {
	home, real := linkedHome(t)
	dir, other := filepath.Join(home, ".persona"), filepath.Join(home, "other")
	node := "persona-node" + programExeSuffix()
	program := func(dir string) string {
		path := filepath.Join(dir, node)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("binary"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const args = "codex-hook --persona-home"
	line := func(bin, args, dir string) string {
		if runtime.GOOS == "windows" {
			return `"` + bin + `" ` + args + ` "` + dir + `"`
		}
		return "exec " + shellQuote(bin) + " " + args + " " + shellQuote(dir)
	}
	bin, otherBin := program(filepath.Join(dir, "bin")), program(filepath.Join(other, "bin"))
	deployBin := program(filepath.Join(dir, "bin", ".deploy-local-aaaaaaaaaaaa.aaaaaa"))
	installed := line(bin, args, dir)
	unclosed := "exec " + shellQuote(bin) + " " + args + " '" + dir
	if runtime.GOOS == "windows" {
		unclosed = strings.TrimSuffix(installed, `"`)
	}
	link := filepath.Join(other, "link") // The OS resolves link/.. to dir, filepath.Clean to other.
	if err := os.Symlink(filepath.Join(dir, "bin"), link); err != nil {
		t.Fatal(err)
	}
	launcher, err := StableCommand(home, dir, bin)
	if err != nil || launcher == installed {
		t.Fatalf("launcher = %q, %v", launcher, err)
	}
	t.Chdir(dir) // The relative command below names the installed node from here.

	const untouched, repaired, moved = "untouched", "repaired", "moved to the launcher"
	const stop, stopHandler = `"Stop":[{"hooks":[H5]}]`, `"Stop":[{"hooks":[{"async":true,"command":CMD,"timeout":5,"type":"command"}]}]`
	for _, tc := range []struct {
		name, want string
		command    string // The installed node's when empty.
		from, to   string // One edit of the template.
	}{
		{name: "installed node", want: untouched},
		{name: "linked home spelling", want: untouched, command: line(filepath.Join(real, ".persona", "bin", node), args, filepath.Join(real, ".persona"))},
		{name: "old command under another key", want: untouched, from: stop, to: `"Stop":[{"hooks":[H5]},{"Hooks":[{"command":"/old/personad hook --codex"}]}]`},
		{name: "already on the launcher", want: untouched, command: launcher},

		{name: "event missing", want: repaired, from: stop + ",", to: ""},
		{name: "duplicate handler", want: repaired, from: stop, to: `"Stop":[{"hooks":[H5,H5]}]`},
		{name: "handler under another event", want: repaired, from: stop, to: stop + `,"SessionEnd":[{"hooks":[H5]}]`},
		{name: "blocking handler", want: repaired, from: stop, to: strings.Replace(stopHandler, `"async":true,`, "", 1)},
		{name: "field in another case", want: repaired, from: stop, to: strings.Replace(stopHandler, `"command":CMD`, `"Command":CMD`, 1)},
		{name: "fields in another order", want: repaired, from: stop, to: `"Stop":[{"hooks":[{"type":"command","timeout":5,"command":CMD,"async":true}]}]`},
		{name: "wrong timeout", want: repaired, from: "H3", to: "H5"},
		{name: "matcher missing", want: repaired, from: `"PreToolUse":[{"matcher":"request_user_input",`, to: `"PreToolUse":[{`},

		{name: "no Persona hooks", want: moved, from: hooksTemplate, to: `{"future":{"n":1},"hooks":{` + userGroups + `]}}`},
		{name: "first handler on the launcher", want: moved, from: `{"hooks":[H5]}],"UserPromptSubmit"`,
			to: `{"hooks":[{"async":true,"command":LAUNCHER,"timeout":5,"type":"command"}]}],"UserPromptSubmit"`},
		{name: "later handler on the launcher", want: moved, from: stop, to: strings.Replace(stopHandler, "CMD", "LAUNCHER", 1)},
		{name: "installed node missing", want: moved},
		{name: "one-shot build", want: moved, command: line(deployBin, args, dir)},
		{name: "binary of another data directory", want: moved, command: line(otherBin, args, dir)},
		{name: "another data directory", want: moved, command: line(otherBin, args, other)},
		{name: "relative paths", want: moved, command: line(filepath.Join("bin", node), args, ".")},
		{name: "unclean directory", want: moved, command: line(otherBin, args, link+string(filepath.Separator)+"..")},
		{name: "unclosed quote", want: moved, command: unclosed},
		{name: "legacy subcommand", want: moved, command: line(bin, "hook --persona-home", dir) + " --codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "installed node missing" {
				if err := os.Remove(bin); err != nil {
					t.Fatal(err)
				}
				defer program(filepath.Dir(bin))
			}
			if tc.command == "" {
				tc.command = installed
			}
			template := strings.Replace(hooksTemplate, tc.from, tc.to, 1)
			if tc.from != "" && template == hooksTemplate {
				t.Fatal("the edit does not apply")
			}
			original := fillHooks(template, tc.command, launcher)
			path := filepath.Join(t.TempDir(), "hooks.json")
			if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Unix(1_700_000_000, 0)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			before, _ := os.Stat(path)
			if changed, err := InstallHooks(path, launcher); err != nil || changed != (tc.want != untouched) {
				t.Fatalf("InstallHooks = %v, %v; want the file %s", changed, err, tc.want)
			}
			if changed, err := InstallHooks(path, launcher); err != nil || changed {
				t.Fatalf("repeated InstallHooks = %v, %v", changed, err)
			}
			body, _ := os.ReadFile(path)
			if tc.want == untouched {
				after, _ := os.Stat(path)
				backups, _ := filepath.Glob(path + ".persona-bak-*")
				if string(body) != original || !os.SameFile(before, after) || !after.ModTime().Equal(old) || len(backups) != 0 {
					t.Fatalf("hooks.json was touched: mtime %v, backups %v\n%s", after.ModTime(), backups, body)
				}
				return
			}
			command := launcher
			if tc.want == repaired {
				command = tc.command
			}
			var got, want any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(fillHooks(hooksTemplate, command, launcher)), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("not the user's hooks and the complete set with %q:\n%s", command, body)
			}
		})
	}
}
