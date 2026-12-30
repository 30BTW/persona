//go:build !windows

package codexwrapper

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
)

func writeWrapper(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func refusalOfWrapper(path, home string) (reason, where string) {
	return CodexWrapperRefusal(path, home, filepath.Join(home, "path", "codex"), 64<<10, codexdiscovery.IsCLIExecutable)
}

// The wrappers people get from a package manager, as the managers wrote them, and small hand-written ones.
func TestCodexWrapperRefusalLetsCommonInstallsThrough(t *testing.T) {
	for _, name := range []string{"pnpm-9.sh", "pnpm-10.sh", "pnpm-12.sh"} {
		body, err := os.ReadFile(filepath.Join("testdata", "codex_wrappers", name))
		if err != nil {
			t.Fatal(err)
		}
		if reason, where := refusalOfWrapper(writeWrapper(t, filepath.Join(t.TempDir(), "codex"), string(body)), "/home/me"); reason != "" {
			t.Errorf("%s: %s at %s", name, reason, where)
		}
	}

	home := t.TempDir()
	// Version managers' own scripts work out the program they run: asdf before 0.16, nodenv.
	asdf := writeWrapper(t, filepath.Join(home, ".asdf", "bin", "asdf"), `#!/usr/bin/env bash
. "$(dirname "$(dirname "$0")")/lib/utils.bash"
find_asdf_cmd() {
  local asdf_cmd_dir
  asdf_cmd_dir="$(asdf_dir)/lib/commands"
  case "$1" in
  'exec') printf "%s %s\n" "$asdf_cmd_dir/command-$1.bash" 2 ;;
  *) find_cmd "$asdf_cmd_dir" "$@" ;;
  esac
}
asdf_cmd() {
  local result
  result="$(find_asdf_cmd "$@")"
  CMD_FILE=${result% *}
  offset=${result##* }
  if [ -x "$CMD_FILE" ]; then
    exec "$CMD_FILE" "${@:${offset}}"
  else
    set -- "${@:${offset}}"
    . "$CMD_FILE"
  fi
}
asdf_cmd "$@"
`)
	nodenv := writeWrapper(t, filepath.Join(home, ".nodenv", "libexec", "nodenv"), `#!/usr/bin/env bash
set -e
abort() { echo "nodenv: $*" >&2; exit 1; }
READLINK=$(type -p greadlink readlink 2>/dev/null | head -n1)
resolve_link() { $READLINK "$1"; }
[[ $NODENV_DIR == /* ]] || cd "$NODENV_DIR" 2>/dev/null || abort "cannot change to $NODENV_DIR"
bin_path="$(abs_dirname "$0")"
export PATH="${bin_path}:${PATH}"
command="$1"
case "$command" in
-h ) exec nodenv-help ;;
* )
  command_path="$(command -v "nodenv-$command" || true)"
  [ -n "$command_path" ] || abort "no such command $command"
  shift 1
  if [ "$1" = --help ]; then exec nodenv-help "$command"; else exec "$command_path" "$@"; fi
  ;;
esac
`)
	oldAsdf := writeWrapper(t, filepath.Join(home, "asdf-0.11"), `#!/usr/bin/env bash
asdf_cmd() {
  local ASDF_CMD_FILE args_offset
  IFS=' ' read -r ASDF_CMD_FILE args_offset <<<"$(find_asdf_cmd "$@")"
  exec "$ASDF_CMD_FILE" "${@:${args_offset}}"
}
asdf_cmd "$@"
`)
	native := writeWrapper(t, filepath.Join(home, "codex-wrapped"), "\x7fELF")
	writeWrapper(t, filepath.Join(home, "path", "codex"), "#!/bin/sh\n. ~/.env\nexec codex \"$@\"\n") // the one on PATH
	for name, body := range map[string]string{
		"asdf shim":          "#!/usr/bin/env bash\n# asdf-plugin: codex 1.0.0\nexec " + asdf + " exec \"codex\" \"$@\" # asdf_allow: ' asdf '\n",
		"asdf 0.11 shim":     "#!/usr/bin/env bash\nexec " + oldAsdf + " exec \"codex\" \"$@\"\n",
		"asdf program":       "#!/usr/bin/env bash\nexec /nowhere/asdf exec \"codex\" \"$@\"\n",
		"nodenv shim":        "#!/usr/bin/env bash\nset -e\n[ -n \"$NODENV_DEBUG\" ] && set -x\n\nprogram=\"${0##*/}\"\n\nexport NODENV_ROOT=\"/x\"\nexec \"" + nodenv + "\" exec \"$program\" \"$@\"\n",
		"mise":               "#!/bin/sh\nexec mise x -- codex \"$@\"\n",
		"nix":                "#! /bin/bash -e\nexport PATH='/nix/store/x/bin'${PATH:+':'}$PATH\nexec -a \"$0\" \"" + native + "\"  \"$@\"\n",
		"env file":           "#!/bin/sh\n. \"$HOME/.codex.env\"\nexec /opt/native/codex \"$@\"\n",
		"env file if there":  "#!/bin/bash -e\n[ -f ~/.env ] && source ~/.env\nexec /opt/native/codex \"$@\"\n",
		"env file exported":  "#!/bin/bash\nexport $(grep -v '^#' ~/.env | xargs)\nexec /opt/native/codex \"$@\"\n",
		"key from a command": "#!/bin/sh\nexport OPENAI_API_KEY=\"$(cat ~/.key)\"\nexec /opt/native/codex \"$@\"\n",
		"project directory":  "#!/bin/sh\n. ~/.env\ncd \"$PROJECT\" || exit $?\nexec /opt/native/codex \"$@\"\n",
		"renamed binary":     "#!/bin/sh\nexec " + native + " \"$@\"\n",
		"helper twice":       "#!/bin/sh\nif [ -t 1 ]; then\n  exec " + asdf + " exec codex --search \"$@\"\nelse\n  exec " + asdf + " exec codex \"$@\"\nfi\n",
		"option with =":      "#!/bin/sh\n. ~/.env\nexec /opt/native/codex --model=\"$CODEX_MODEL\" \"$@\"\n",
		"env for the call":   "#!/bin/sh\n. ~/.env\nexec env OPENAI_API_KEY=\"$KEY\" /opt/native/codex \"$@\"\n",
		"own name":           "#!/bin/bash\n. ~/.env\nexec -a \"$0\" /opt/native/codex \"$@\"\n",
		"option value":       "#!/bin/sh\n. ~/.env\nexec /opt/native/codex --model \"$CODEX_MODEL\" -c \"model_provider=$P\" \"$@\"\n",
		"known arguments":    "#!/bin/sh\n. ~/.env\nS=--search\nexec /opt/native/codex $S --model o3 \"$@\"\n",
		"remote in comment":  "#!/bin/sh\n# never pass --remote here\n. ~/.env\nexec /opt/native/codex \"$@\"\n",
		"PATH and full path": "#!/bin/sh\n. ~/.env\nexport PATH=\"$HOME/node/bin:$PATH\"\nexec /opt/native/codex \"$@\"\n",
	} {
		if reason, where := refusalOfWrapper(writeWrapper(t, filepath.Join(t.TempDir(), "codex"), body), home); reason != "" {
			t.Errorf("%s: %s at %s", name, reason, where)
		}
	}
}

// What rules a script out for an ordinary session too, with the place named. What cannot be worked out is refused.
func TestCodexWrapperRefusalNamesReasonAndPlace(t *testing.T) {
	home := t.TempDir()
	helper := writeWrapper(t, filepath.Join(home, "helper"), "#!/bin/sh\n. ~/.env\nexec /opt/codex-real --\"remote\" ws://example.invalid \"$@\"\n")
	argsHelper := writeWrapper(t, filepath.Join(home, "args-helper"), "#!/bin/sh\nexec /opt/real $CODEX_ARGS \"$@\"\n")
	python := writeWrapper(t, filepath.Join(home, "wrap.py"), "#!/usr/bin/env python3\nimport os, sys\nos.execv('/opt/codex', ['codex', '--' + 'remote'] + sys.argv[1:])\n")
	inner := writeWrapper(t, filepath.Join(home, "inner", "codex"), "#!/bin/sh\nexec codex \"$@\"\n")
	noShebang := writeWrapper(t, filepath.Join(home, "no-shebang"), "exec /opt/native/codex \"$@\"\n")
	tooLong := "#!/bin/sh\n" + strings.Repeat(": more than sixty-four KiB of this\n", 2000) + "exec /opt/native/codex --remote ws://example.invalid \"$@\"\n"
	longHelper := writeWrapper(t, filepath.Join(home, "long"), tooLong)
	chain := func(name, line string) (first, fifth string) { // five scripts below the wrapper
		next := "/opt/native/codex --remote ws://example.invalid"
		for i := 5; i > 0; i-- {
			first = writeWrapper(t, filepath.Join(home, name, strconv.Itoa(i)), "#!/bin/sh\n"+line+"exec "+next+" \"$@\"\n")
			if i == 5 {
				fifth = first
			}
			next = first
		}
		return first, fifth
	}
	pathCodex := writeWrapper(t, filepath.Join(home, "path", "codex"), "#!/bin/sh\nexec /opt/native/codex --remote ws://example.invalid \"$@\"\n")
	envChain, envChainEnd := chain("env-chain", ". /dev/null\n")
	plainChain, plainChainEnd := chain("plain-chain", "")
	pnpm, err := os.ReadFile(filepath.Join("testdata", "codex_wrappers", "pnpm-12.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const remote, arguments, lookup, unreadable = CodexWrapperRemote, CodexWrapperArguments, CodexWrapperLookup, CodexWrapperUnreadable
	for _, tc := range []struct{ name, body, reason, where string }{
		// --remote, however it is written.
		{"in a branch", "#!/bin/sh\n. ~/.env\nif [ -n \"$R\" ]; then\n  exec /opt/native/codex --remote \"$R\" \"$@\"\nfi\nexec /opt/native/codex \"$@\"\n", remote, ":4"},
		{"past the audited lines", "#!/bin/sh\n" + strings.Repeat(": more\n", 60) + ". ~/.env\nexec /opt/native/codex --remote=ws://example.invalid \"$@\"\n", remote, ":63"},
		{"in a pnpm shim", strings.ReplaceAll(string(pnpm), "/bin/codex.js' \"$@\"", "/bin/codex.js' --remote ws://example.invalid \"$@\""), remote, ":"},
		{"put before the args", "#!/bin/sh\nset -- --remote ws://example.invalid \"$@\"\n. ~/.env\nexec /opt/native/codex \"$@\"\n", remote, ":2"},
		{"in a helper", "#!/bin/sh\n. ~/.env\nexec " + helper + " \"$@\"\n", remote, helper + ":3"},
		{"quoted, through node", "#!/bin/sh\nexec node /opt/codex.js --\"remote\" ws://example.invalid \"$@\"\n", remote, ":2"},
		{"quoted, renamed binary", "#!/bin/sh\nexec /opt/codex-real --\"remote\" ws://example.invalid \"$@\"\n", remote, ":2"},
		{"escaped, renamed binary", "#!/bin/sh\nexec /opt/codex-real --re\\mote ws://example.invalid \"$@\"\n", remote, ":2"},
		{"through a function", "#!/usr/bin/env bash\nrun() { exec /opt/native/codex \"$@\"; }\nA=\"--rem\"; B=\"ote\"\nrun \"$A$B\" ws://example.invalid \"$@\"\n", remote, ":4"},
		{"alias", "#!/usr/bin/env bash\nshopt -s expand_aliases\nalias r=\"--rem\"\"ote\"\nexec /opt/native/codex r ws://example.invalid \"$@\"\n", remote, ":3"},
		{"in eval", "#!/bin/sh\neval \"exec /opt/native/codex --remote $R\"\n", remote, ":2"},
		{"codex on PATH, from a branch", "#!/bin/sh\nif [ -f ~/.env ]; then exec codex --profile work \"$@\"; else exec codex \"$@\"; fi\n", remote, pathCodex + ":2"},
		{"codex on PATH, from a function", "#!/bin/sh\nrun() { exec codex \"$@\"; }\nrun \"$@\"\n", remote, pathCodex + ":2"},
		{"codex on PATH, from one branch", "#!/bin/sh\nif [ -t 1 ]; then exec codex \"$@\"; fi\nexec /opt/native/codex \"$@\"\n", remote, pathCodex + ":2"},
		// Arguments and commands without a value.
		{"ANSI-C quoting", "#!/usr/bin/env bash\nexec /opt/native/codex $'\\x2d\\x2dremote' ws://example.invalid \"$@\"\n", arguments, ":2"},
		{"flag with an open end", "#!/bin/sh\n. \"$HOME/.codex.env\"\nexec /opt/native/codex --\"$FLAG\" ws://example.invalid \"$@\"\n", arguments, ":3"},
		{"replaced text", "#!/usr/bin/env bash\nF=\"XXremote\"\nexec /opt/native/codex \"${F/XX/--}\" ws://example.invalid \"$@\"\n", arguments, ":3"},
		{"changed case", "#!/usr/bin/env bash\nF=\"--REMOTE\"\nexec /opt/native/codex \"${F,,}\" ws://example.invalid \"$@\"\n", arguments, ":3"},
		{"appended text", "#!/usr/bin/env bash\nF=\"--rem\"\nF+=\"ote\"\nexec /opt/native/codex \"$F\" ws://example.invalid \"$@\"\n", arguments, ":4"},
		{"sh -c", "#!/bin/sh\nexec /bin/sh -c 'exec \"$0\" --\"remote\" ws://example.invalid \"$@\"' /opt/native/codex \"$@\"\n", arguments, ":2"},
		{"env -S", "#!/bin/sh\nexec env -S '/opt/native/codex --\"remote\" ws://example.invalid' \"$@\"\n", arguments, ":2"},
		{"env --split-string=", "#!/bin/sh\nexec env --split-string='/opt/native/codex --\"remote\" ws://example.invalid' \"$@\"\n", arguments, ":2"},
		{"env -S attached", "#!/bin/sh\nexec env -S'/opt/native/codex --\"remote\" ws://example.invalid' \"$@\"\n", arguments, ":2"},
		{"unquoted name for exec", "#!/bin/bash\n. ~/.env\nexec -a $NAME /opt/native/codex \"$@\"\n", arguments, ":3"},
		{"unquoted value for env", "#!/bin/sh\n. ~/.env\nexec env FOO=$VAL /opt/native/codex \"$@\"\n", arguments, ":3"},
		{"unquoted value with =", "#!/bin/sh\n. ~/.env\nexec /opt/native/codex --model=$MODEL \"$@\"\n", arguments, ":3"},
		{"eval of quoted text", "#!/bin/sh\neval 'exec \"/opt/native/codex\" --\"remote\" ws://example.invalid \"$@\"'\n", arguments, ":2"},
		{"eval of a variable", "#!/bin/sh\neval \"$HIDDEN_CMD\"\n", arguments, ":2"},
		{"args from the env file", "#!/bin/sh\n. ~/.env\nexec /opt/native/codex $CODEX_ARGS \"$@\"\n", arguments, ":3"},
		{"args set after use", "#!/bin/sh\nexec /opt/native/codex $CODEX_ARGS \"$@\"\nCODEX_ARGS=\"\"\n", arguments, ":2"},
		{"args set after file and use", "#!/bin/sh\n. \"$HOME/.codex.env\"\nexec /opt/native/codex $A \"$@\"\nA=\"\"\n", arguments, ":3"},
		{"args set for the call", "#!/bin/sh\n. ~/.env\nA= /opt/native/codex $A \"$@\"\n", arguments, ":3"},
		{"args the file replaces", "#!/bin/sh\nA=\n. ~/.env\nexec /opt/native/codex $A \"$@\"\n", arguments, ":4"},
		{"args read from a file", "#!/usr/bin/env bash\nA=\"\"\nread -r A < \"$HOME/.flags\"\nexec /opt/native/codex $A \"$@\"\n", arguments, ":4"},
		{"args a function sets", "#!/bin/sh\nA=\nset_args() { A=$X; }\nset_args\nexec /opt/native/codex $A \"$@\"\n", arguments, ":5"},
		{"args a function uses", "#!/bin/sh\nA=\nrun() { exec /opt/native/codex $A \"$@\"; }\nA=$X\nrun \"$@\"\n", arguments, ":3"},
		{"unquoted option value", "#!/bin/sh\n. \"$HOME/.codex.env\"\nexec /opt/native/codex --model $MODEL_AND_FLAGS \"$@\"\n", arguments, ":3"},
		{"list as option value", "#!/bin/bash\nexec /opt/native/codex --model \"${M[@]}\" \"$@\"\n", arguments, ":2"},
		{"without $@", "#!/bin/sh\nexec /opt/native/codex $CODEX_ARGS \"$1\" \"$2\"\n", arguments, ":2"},
		{"array built in a loop", "#!/usr/bin/env bash\nargs=($CODEX_ARGS)\nfor a; do args+=(\"$a\"); done\nexec /opt/native/codex \"${args[@]}\"\n", arguments, ":4"},
		{"args after ours", "#!/bin/sh\nexec /opt/codex-real \"$@\" \"$CODEX_EXTRA\"\n", arguments, ":2"},
		{"args set as ours", "#!/bin/sh\nset -- $CODEX_ARGS \"$@\"\nexec /opt/native/codex \"$@\"\n", arguments, ":2"},
		{"args in a helper", "#!/bin/sh\nexec " + argsHelper + " \"$@\"\n", arguments, argsHelper + ":2"},
		{"optional option", "#!/bin/sh\n. ~/.env\nexec /opt/native/codex ${P:+--profile \"$P\"} \"$@\"\n", arguments, ":3"},
		// Which program runs.
		{"relative codex", "#!/bin/sh\n. ~/.env\nexec ./codex \"$@\"\n", lookup, ":3"},
		{"relative codex in a variable", "#!/bin/sh\nC=./codex\nexec \"$C\" \"$@\"\n", lookup, ":3"},
		{"changed PATH", "#!/bin/sh\n. ~/.env\nexport PATH=/alt\nexec codex \"$@\"\n", lookup, ":4"},
		{"changed PATH, codex in a variable", "#!/bin/sh\nexport PATH=/alt\nC=codex\nexec \"$C\" \"$@\"\n", lookup, ":4"},
		{"env PATH", "#!/bin/sh\nexec env PATH=/alt codex \"$@\"\n", lookup, ":2"},
		{"PATH for a helper", "#!/bin/sh\nexport PATH=/alt\nexec " + inner + " \"$@\"\n", lookup, inner + ":2"},
		{"unset program", "#!/bin/sh\nexec \"$UNKNOWN_CODEX\" \"$@\"\n", lookup, ":2"},
		{"program from a command", "#!/bin/sh\nC=$(command -v codex-real)\nexec \"$C\" \"$@\"\n", lookup, ":3"},
		{"another node program", "#!/bin/sh\nexec node /opt/wrap.js \"$@\"\n", lookup, ":2"},
		// Scripts Persona cannot read to the end.
		{"over 64 KiB", tooLong, unreadable, ""},
		{"helper over 64 KiB", "#!/bin/sh\n. ~/.env\nexec " + longHelper + " \"$@\"\n", unreadable, longHelper},
		{"five scripts deep", "#!/bin/sh\n. /dev/null\nexec " + envChain + " \"$@\"\n", unreadable, envChainEnd},
		{"five plain scripts deep", "#!/bin/sh\nexec " + plainChain + " \"$@\"\n", unreadable, plainChainEnd},
		{"python helper", "#!/bin/sh\nexec " + python + " \"$@\"\n", unreadable, python},
		{"python wrapper", "#!/usr/bin/env python3\nimport os\nos.execv('/opt/codex', ['codex', '--' + 'remote'])\n", unreadable, ""},
		{"helper without #!", "#!/bin/sh\nexec " + noShebang + " \"$@\"\n", unreadable, noShebang},
		{"does not parse", "#!/bin/sh\nexec /opt/native/codex \"$@\n", unreadable, ""},
		{"not there", "", unreadable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "codex")
			if tc.body != "" {
				writeWrapper(t, path, tc.body)
			}
			if !strings.HasPrefix(tc.where, "/") {
				tc.where = path + tc.where
			}
			if reason, where := refusalOfWrapper(path, home); reason != tc.reason || !strings.HasPrefix(where, tc.where) {
				t.Errorf("CodexWrapperRefusal = %q at %q, want %q at %q", reason, where, tc.reason, tc.where)
			}
			// The audit of the head, which a start asks first, neither panics nor vouches for it.
			if _, hasRemote, _, unverified := AuditCodexScriptFile(path, home, 64<<10, 16<<10, 40, codexdiscovery.IsCLIExecutable); !hasRemote && !unverified {
				t.Error("AuditCodexScriptFile vouches for the script")
			}
		})
	}
}
