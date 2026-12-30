package probe

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// What a file takes out of the environment it was given is not the agent's, however the function set it (#40403). gone
// holds only what is certainly taken out, since callers then read the default config directory for it; anything the
// text does not settle leaves the function's value out and marks the environment unsure.
func TestLauncherProbeOverWhatAFileDrops(t *testing.T) {
	fn := map[string]string{"A": "fn", "B": "fn"}
	onlyB, none := map[string]string{"B": "fn"}, map[string]string{}
	shell := map[string]string{"A": "sh", "C": "sh"}
	text := func(head string) (string, error) { return head, nil } // the path is the text
	const run = "\nexec claude \"$@\""
	for _, c := range []struct {
		name, head, helper string
		fnUnset            []string
		script, want       map[string]string
		gone               []string
		unsure             bool
	}{
		{name: "nothing", head: `exec claude "$@"`, want: fn},

		// unset, and what brings a variable back afterwards.
		{name: "unset", head: "unset A B" + run, want: none, gone: []string{"A"}, unsure: true},
		{name: "unset on the agent's line", head: `unset A; exec claude "$@"`, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "unset, then set again", head: "unset A\nexport A=new" + run, script: map[string]string{"A": "new"}, want: map[string]string{"A": "new", "B": "fn"}, unsure: true},
		{name: "unset, then exported unreadably", head: "unset A C\nexport A=\"$HOME/x\"; export C=\"$HOME\"" + run, want: onlyB, unsure: true},
		{name: "unset, then assigned", head: "unset A\nA=1" + run, want: onlyB, unsure: true},
		{name: "unset, then assigned in front of the agent", head: "unset A\nA=\"$HOME\" exec claude \"$@\"", want: onlyB, unsure: true},
		{name: "unset, then declared", head: "unset A\ndeclare -x A=\"$HOME\"" + run, want: onlyB, unsure: true},
		{name: "unset, then command export", head: "unset A\ncommand export A=\"$HOME\"" + run, want: onlyB, unsure: true},
		{name: "unset, then export without a value", head: "unset A\nexport A" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "export of two, one naked", head: "unset A C\nexport A C=1" + run, script: map[string]string{"C": "1"}, want: map[string]string{"B": "fn", "C": "1"}, gone: []string{"A"}, unsure: true},
		{name: "unset, then a sourced file", head: "unset A\n. \"$HOME/env\"" + run, fnUnset: []string{"C"}, want: onlyB, unsure: true},
		{name: "unset, then eval", head: "unset A\neval \"$SETUP\"" + run, want: onlyB, unsure: true},
		{name: "the function's unset, set unreadably", head: "export C=\"$HOME\"" + run, fnUnset: []string{"C"}, want: fn, unsure: true},
		{name: "the function's unset, set", head: "export C=1" + run, fnUnset: []string{"C"}, script: map[string]string{"C": "1"}, want: map[string]string{"A": "fn", "B": "fn", "C": "1"}},

		// Where it stands: only what certainly runs, before the agent, counts as taken out.
		{name: "unset in a branch", head: "if [ -n \"$X\" ]; then unset A; fi" + run, want: onlyB, unsure: true},
		{name: "unset in a one-line branch, then set in one", head: "unset A\nif x; then A=1; fi" + run, want: onlyB, unsure: true},
		{name: "unset after &&", head: "true && unset A" + run, want: onlyB, unsure: true},
		{name: "unset after ||", head: "test -n \"$X\" || unset A" + run, want: onlyB, unsure: true},
		{name: "unset before &&", head: "unset A && true" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "after a guard that exits", head: "[ -n \"$X\" ] || exit 1\nunset A" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "unset in a subshell", head: "(unset A)" + run, want: onlyB, unsure: true},
		{name: "unset in a pipeline", head: "unset A | cat" + run, want: onlyB, unsure: true},
		{name: "unset in the background", head: "unset A &" + run, want: onlyB, unsure: true},
		{name: "unset in a case", head: "case \"$X\" in\n  a) unset A ;;\nesac" + run, want: onlyB, unsure: true},
		{name: "unset in a loop", head: "for x in 1; do unset A; done" + run, want: onlyB, unsure: true},
		{name: "unset in a function", head: "f() { local C; unset A; }\nf" + run, want: onlyB, unsure: true},
		{name: "unset in braces", head: "{ unset A; }" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "unset after the agent", head: "exec claude \"$@\"\nunset A", want: fn},

		// How it is written.
		{name: "command unset", head: "command unset A" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "a continued line", head: "unset \\\n  A" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "quoted words", head: "'unset' \"A\"" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "unset in quotes is text", head: "echo \"unset A\"; echo 'unset B'" + run, want: fn},
		{name: "unset in a here-document", head: "cat <<EOF\nunset A\nEOF" + run, want: fn},
		{name: "unset -v", head: "unset -v A" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "unset -f", head: "unset -f A" + run, want: fn},
		{name: "unset of a name in a variable", head: "unset \"$NAME\"" + run, want: fn, unsure: true},
		{name: "unset of a pattern", head: "unset -m 'A*'" + run, want: fn, unsure: true},
		{name: "assigned without export", head: "A=/one" + run, want: fn, unsure: true},
		{name: "declared without export", head: "declare A=/one" + run, want: fn, unsure: true},
		{name: "typeset -x", head: "typeset -x A=/one" + run, want: fn, unsure: true},
		{name: "appended to", head: "A+=x" + run, want: fn, unsure: true},
		{name: "appended to and exported", head: "export A+=x" + run, want: fn, unsure: true},
		{name: "a variable it was not given", head: "D=/one\nexport E=\"$HOME\"" + run, want: fn},
		{name: "exported, then appended to", head: "export A=/one\nA+=x" + run, script: map[string]string{"A": "/one"}, want: map[string]string{"A": "/one", "B": "fn"}, unsure: true},
		{name: "exported, then typeset", head: "export A=/one\ntypeset -x A=/two" + run, script: map[string]string{"A": "/one"}, want: map[string]string{"A": "/one", "B": "fn"}, unsure: true},
		{name: "exported, then assigned", head: "export A=/one\nA=/two" + run, script: map[string]string{"A": "/two"}, want: map[string]string{"A": "/two", "B": "fn"}},
		{name: "export -n", head: "export -n A" + run, want: onlyB, unsure: true},

		// env and exec, on the agent's command only.
		{name: "env -u", head: `exec env -u A claude "$@"`, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "env -u joined and --unset=", head: `exec /usr/bin/env -uA --unset=B claude "$@"`, want: none, gone: []string{"A"}, unsure: true},
		{name: "env -u on a path to the agent", head: `exec env -u A "$BIN/claude" "$@"`, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "env -u on what exec hands over to in a variable", head: `exec env -u A "$BIN" "$@"`, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "env -u on a command in a variable", head: "env -u A \"$BIN\" \"$@\"" + run, want: onlyB, unsure: true},
		{name: "env -u on another command first", head: "env -u A helper \"$@\"" + run, want: fn},
		{name: "env -u on a codex that is not the last", head: "env -u A codex \"$@\"\nexec claude \"$@\"", want: fn},
		{name: "env -u on the last codex", head: `env -u A codex "$@"`, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "a call that forwards nothing", head: "env -u A claude --version" + run, want: fn},
		{name: "env -i", head: `exec env -i claude "$@"`, want: none, gone: []string{"A", "C"}, unsure: true},
		{name: "exec -c", head: `exec -c claude "$@"`, want: none, gone: []string{"A", "C"}, unsure: true},
		{name: "env -i, then set", head: `exec env -i A=new claude "$@"`, script: map[string]string{"A": "new"}, want: map[string]string{"A": "new"}, gone: []string{"C"}, unsure: true},
		{name: "env -i, then set to what the text does not say", head: `exec env -i A="$X" claude "$@"`, want: none, gone: []string{"C"}, unsure: true},
		{name: "env -i, then passed on", head: `exec env -i A="$A" C="$C" claude "$@"`, want: none, unsure: true},
		{name: "set to what the text does not say", head: `C="$HOME/bin:$C" exec claude "$@"`, want: fn, unsure: true},
		{name: "set over by the file", head: `A=new exec claude "$@"`, script: map[string]string{"A": "new"}, want: map[string]string{"A": "new", "B": "fn"}},
		{name: "a comment and another command's env -i", head: "# unset B\nT=$(env -i helper)\nenv -u B helper\nexec claude \"$@\"", want: fn},

		// A helper the file execs, and a head cut short.
		{name: "env -u in front of the helper", head: `exec env -u A /x/helper "$@"`, helper: `exec claude "$@"`, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "env -i in front of another program", head: `exec env -i /x/other "$@"`, want: none, gone: []string{"A", "C"}, unsure: true},
		{name: "the helper unsets", head: `exec /x/helper "$@"`, helper: "unset A" + run, want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "after an exec of the helper", head: "exec /x/helper \"$@\"\nunset A", want: fn},
		{name: "cut short after the agent", head: "unset A" + run + "\nif true; then", want: onlyB, gone: []string{"A"}, unsure: true},
		{name: "cut short before the agent", head: "unset A\nif true; then", want: onlyB, gone: []string{"A"}, unsure: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := []string{"#!/bin/sh\n" + c.head}
			if c.helper != "" {
				files = append(files, "#!/bin/sh\n"+c.helper)
			}
			over, gone, unsure := LauncherProbeOver(fn, c.script, shell, c.fnUnset, text, files...)
			if !maps.Equal(over, c.want) || !slices.Equal(gone, c.gone) || unsure != c.unsure {
				t.Errorf("env %v, unset %v, unsure %v", over, gone, unsure)
			}
		})
	}
}

// A launcher the shell finds as a file is reported, never run, whether the shell finds it for the name itself or a
// launcher's function forwards to it (`function mycc { command mycc "$@"; }`, #40403).
func TestLauncherProbeDoesNotRunAFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash and zsh login shells: a Windows node probes with PowerShell")
	}
	probeArgs := []string{"--model", "m-1"}
	command := "mycc --model m-1"
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skip("no " + shell)
			}
			// run runs mycc's probe in shell with defs in its rc file and, on PATH, a script mycc and a fake claude that
			// record each run; neither may run. err is the probe shell's: the launcher's own exit status.
			run := func(t *testing.T, defs string) (report, script string, err error) {
				t.Helper()
				home := t.TempDir()
				bin := filepath.Join(home, "bin")
				if err := os.Mkdir(bin, 0o700); err != nil {
					t.Fatal(err)
				}
				for name, body := range map[string]string{
					"claude":  "#!/bin/sh\necho claude >> \"$HOME/runs\"\n",
					"mycc":    "#!/bin/sh\necho mycc >> \"$HOME/runs\"\nexec claude \"$@\"\n",
					"mytoken": "#!/bin/sh\necho token-from-helper\n",
				} {
					if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				rc := "export PATH=\"$HOME/bin:$PATH\"\nexport MYCC_FROM_RC=1\nexport ANTHROPIC_MODEL=from-the-rc\n" + defs + "\n"
				if err := os.WriteFile(filepath.Join(home, map[string]string{"bash": ".bashrc", "zsh": ".zshrc"}[shell]), []byte(rc), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(context.Background(), path, "-ic", LauncherProbeScript("mycc", command))
				cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb"}
				out, err := cmd.Output()
				if runs, _ := os.ReadFile(filepath.Join(home, "runs")); len(runs) != 0 {
					t.Errorf("the probe ran: %q", runs)
				}
				return string(out), filepath.Join(bin, "mycc"), err
			}
			probe := func(t *testing.T, defs string) (agent, file string, args []string, env, base map[string]string, unset []string, called bool, script string) {
				t.Helper()
				report, script, err := run(t, defs)
				if err != nil {
					t.Fatalf("%v:\n%s", err, report)
				}
				agent, file, args, env, base, unset, called = ParseLauncherProbe(report)
				return agent, file, args, env, base, unset, called, script
			}

			t.Run("the shell finds the file", func(t *testing.T) {
				agent, file, args, env, base, _, called, script := probe(t, "")
				if agent != "" || file != script || called || len(args) != 0 || len(env) != 0 || base["MYCC_FROM_RC"] != "1" {
					t.Fatalf("agent %q, file %q, called %v, args %q, env %q", agent, file, called, args, env)
				}
			})

			t.Run("a function forwards arguments and environment", func(t *testing.T) {
				agent, file, args, env, base, unset, called, script := probe(t, `function mycc {
  export ANTHROPIC_AUTH_TOKEN=from-the-function
  unset MYCC_FROM_RC ANTHROPIC_MODEL
  MYCC_PREFIX=1 ANTHROPIC_BASE_URL=https://gw.example.com command mycc --teammate-mode in-process "$@"
}`)
				want := append([]string{"--teammate-mode", "in-process"}, probeArgs...)
				if agent != "" || file != script || !called || !slices.Equal(args, want) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
				if env["ANTHROPIC_AUTH_TOKEN"] != "from-the-function" || env["ANTHROPIC_BASE_URL"] != "https://gw.example.com" || env["MYCC_PREFIX"] != "1" {
					t.Errorf("env %q", env)
				}
				if base["MYCC_FROM_RC"] != "1" || !slices.Equal(unset, []string{"ANTHROPIC_MODEL", "MYCC_FROM_RC"}) {
					t.Errorf("unset %q", unset)
				}
				// The file's own values go over the function's, and what it sets again is no longer taken away.
				over, still, _ := LauncherProbeOver(env, map[string]string{"ANTHROPIC_MODEL": "from-the-file", "MYCC_PREFIX": "2"}, base, unset, nil)
				if over["ANTHROPIC_AUTH_TOKEN"] != "from-the-function" || over["ANTHROPIC_MODEL"] != "from-the-file" || over["MYCC_PREFIX"] != "2" ||
					!slices.Equal(still, []string{"MYCC_FROM_RC"}) {
					t.Errorf("over %q, unset %q", over, still)
				}
			})

			t.Run("a function passes no arguments", func(t *testing.T) {
				_, file, args, _, _, _, called, script := probe(t, `function mycc { command mycc; }`)
				if file != script || !called || len(args) != 0 {
					t.Fatalf("file %q, called %v, args %q", file, called, args)
				}
			})

			t.Run("a call of the same name after an agent", func(t *testing.T) {
				agent, file, args, _, _, _, called, script := probe(t, `function mycc { (claude --version); command mycc "$@"; }`)
				if agent != "" || file != script || !called || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
			})

			t.Run("an agent after a call of the same name", func(t *testing.T) {
				agent, file, args, _, _, _, called, _ := probe(t, `function mycc { (command mycc warm-up); claude "$@"; }`)
				if agent != "claude" || file != "" || called || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
			})

			for _, call := range []string{`command -- mycc "$@"`} {
				t.Run(call, func(t *testing.T) {
					_, file, args, _, _, _, called, script := probe(t, "function mycc { "+call+"; }")
					if file != script || !called || !slices.Equal(args, probeArgs) {
						t.Errorf("file %q, called %v, args %q", file, called, args)
					}
				})
			}

			for _, call := range []string{`command -- claude "$@"`, `command -p env A=1 claude "$@"`} {
				t.Run(call, func(t *testing.T) {
					agent, _, args, _, _, _, _, _ := probe(t, "function mycc { "+call+"; }")
					if agent != "claude" || !slices.Equal(args, probeArgs) {
						t.Errorf("agent %q, args %q", agent, args)
					}
				})
			}

			for _, body := range []string{
				`A=1 command mycc "$@"`, `true; command mycc "$@"`, `true && command mycc "$@"`, `false || command mycc "$@"`,
				"command \\\n mycc \"$@\"", `\command mycc "$@"`, `'command' mycc "$@"`, `command 'mycc' "$@"`,
				`command command mycc "$@"`, `command -- command -p -- mycc "$@" || command mycc "$@"`,
				`env A=1 mycc "$@"`, `command env mycc "$@"`,
			} {
				t.Run(body, func(t *testing.T) {
					_, file, args, _, _, _, called, script := probe(t, "function mycc { "+body+"; }")
					if file != script || !called || !slices.Equal(args, probeArgs) {
						t.Errorf("file %q, called %v, args %q", file, called, args)
					}
				})
			}

			if shell == "zsh" {
				for _, body := range []string{`noglob command mycc "$@"`, `nocorrect command mycc "$@"`} {
					t.Run(body, func(t *testing.T) {
						_, file, args, _, _, _, called, script := probe(t, "function mycc { "+body+"; }")
						if file != script || !called || !slices.Equal(args, probeArgs) {
							t.Errorf("file %q, called %v, args %q", file, called, args)
						}
					})
				}
			}

			// `command -p` looks on the system's default path, whatever PATH holds; a getconf of the test's names it.
			defaultPath := `mkdir "$HOME/default"; printf '#!/bin/sh\necho "$HOME/default"\n' >"$HOME/bin/getconf"; chmod +x "$HOME/bin/getconf"
`
			t.Run("command -p finds the file on the default path", func(t *testing.T) {
				for _, body := range []string{`command -p mycc "$@"`, `command -p -- mycc "$@"`, `command command -p mycc "$@"`} {
					_, file, args, env, _, _, called, script := probe(t, defaultPath+`cp "$HOME/bin/mycc" "$HOME/default/mycc"
function mycc { `+body+`; }`)
					want := filepath.Join(filepath.Dir(filepath.Dir(script)), "default", "mycc")
					if file != want || !called || !slices.Equal(args, probeArgs) || env["PATH"] != "" {
						t.Errorf("%s: file %q, called %v, args %q, PATH %q", body, file, called, args, env["PATH"])
					}
				}
			})

			t.Run("command -p with no file on the default path", func(t *testing.T) {
				for _, body := range []string{`command -p mycc "$@" || claude "$@"`, `command -p -- mycc "$@" || claude "$@"`} {
					agent, file, _, _, _, _, _, _ := probe(t, defaultPath+"function mycc { "+body+"; }")
					if agent != "claude" || file != "" {
						t.Errorf("%s: agent %q, file %q", body, agent, file)
					}
				}
			})

			t.Run("a lookup of its own name is the shell's", func(t *testing.T) {
				agent, _, _, env, _, _, _, script := probe(t,
					`function mycc { unset -f mycc; ANTHROPIC_BASE_URL=$(command -v mycc) claude "$@"; }`)
				if agent != "claude" || env["ANTHROPIC_BASE_URL"] != script {
					t.Fatalf("agent %q, found %q", agent, env["ANTHROPIC_BASE_URL"])
				}
			})

			t.Run("a launcher that narrowed PATH", func(t *testing.T) {
				_, file, _, _, _, _, called, script := probe(t, `function mycc { local PATH="$HOME/bin"; command mycc "$@"; }`)
				if file != script || !called {
					t.Fatalf("file %q, called %v", file, called)
				}
			})

			// A report captured by the launcher would put the probe shell's environment, keys and all, in its variables.
			t.Run("captured output then an agent", func(t *testing.T) {
				report, _, err := run(t, `function mycc { local x; x=$(command mycc url); ANTHROPIC_BASE_URL=$x claude "$@"; }`)
				agent, file, _, env, _, _, _ := ParseLauncherProbe(report)
				if err != nil || agent != "claude" || file != "" || env["ANTHROPIC_BASE_URL"] != "" {
					t.Fatalf("agent %q, file %q, URL %q (%v)", agent, file, env["ANTHROPIC_BASE_URL"], err)
				}
				lines := 0
				for _, line := range strings.Split(report, "\n") {
					if strings.HasPrefix(line, LauncherProbeMarker) {
						lines++
					}
				}
				if n := strings.Count(report, LauncherProbeMarker); n != lines {
					t.Errorf("the report is inside a value: %d markers on %d lines", n, lines)
				}
			})

			t.Run("captured output and no agent", func(t *testing.T) {
				for _, body := range []string{`local x; x=$(command mycc url)`, `command mycc url | cat`} {
					report, _, _ := run(t, "function mycc { "+body+"; }") // the launcher's own exit status is left as it is
					if agent, file, _, _, _, _, _ := ParseLauncherProbe(report); agent != "" || file != "" {
						t.Errorf("%s: agent %q, file %q", body, agent, file)
					}
				}
			})

			t.Run("a background process does not hold the probe", func(t *testing.T) {
				start := time.Now()
				_, file, _, _, _, _, called, script := probe(t, `function mycc { sleep 5 >/dev/null 2>&1 & command mycc "$@"; }`)
				if file != script || !called || time.Since(start) > 4*time.Second {
					t.Fatalf("file %q, called %v after %v", file, called, time.Since(start))
				}
			})

			t.Run("another command runs through command first", func(t *testing.T) {
				agent, file, args, env, _, _, _, _ := probe(t,
					`function mycc { local token; token=$(command mytoken); env ANTHROPIC_AUTH_TOKEN=$token claude "$@"; }`)
				if agent != "claude" || file != "" || env["ANTHROPIC_AUTH_TOKEN"] != "token-from-helper" || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, args %q, token %q", agent, file, args, env["ANTHROPIC_AUTH_TOKEN"])
				}
			})
		})
	}
}
