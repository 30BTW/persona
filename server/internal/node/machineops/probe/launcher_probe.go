package probe

import (
	"bufio"
	"fmt"
	"sort"
	"strings"
)

// The bash/zsh launcher probe: node runs a ~/.zshrc launcher in a subshell with `claude`, `codex`, `traex`, `command`
// and `env` stubbed out, so that instead of starting anything they print the environment and arguments the agent would
// have got. `command env …` goes to the env stub, not to the real /usr/bin/env, which would start the real agent
// (#5972). LauncherProbeScript is that harness; ParseLauncherProbe reads its output.

// LauncherProbeMarker starts every line of a probe's report.
const LauncherProbeMarker = "__PERSONA_LAUNCHER_PROBE__"

// LauncherProbeEnv defines __jp_env, which prints the environment NUL-separated.
const LauncherProbeEnv = `__jp_env() { /usr/bin/env | while IFS= read -r __jp_line; do printf '%s\0' "$__jp_line"; done; }`

// LauncherProbeShellEnv reports the shell's environment, after LauncherProbeEnv.
const LauncherProbeShellEnv = `printf '\n%s' '` + LauncherProbeMarker + ` base '; __jp_env; printf '\n'`

// LauncherProbeScript runs launcher name (command: the name and its quoted arguments) with the agents stubbed, unless
// the shell finds a file for it (PATH): a script runs in a process of its own, which the stubs do not reach, so it would
// start the real agent; it is reported ("file") to be read instead. So is the file a launcher's function forwards to
// under its own name (`command <name>`, also behind -p, -- or another `command`, and `env <name>`), with the arguments
// and environment it passed ("file", "arg" and "env" lines); `command` runs any other name, which a launcher may need
// first (a token), and answers its own lookups (-v, -V). With -p the file is looked for on the system's default path,
// and when there is none the call fails rather than reach the builtin: a file that exists is never run.
//
// A call of the own name whose output the launcher took (`x=$(command <name> …)`, a pipe) neither runs the file nor
// reports it, and fails: the report carries the shell's environment, keys included, and would end up in the launcher's
// variables. __jp_out tells by the device and inode of stdout. It opens descriptor 3 only while it looks: a descriptor
// left open (`exec 3>&1`) is inherited by a process the launcher starts in the background, which then holds the probe's
// pipe until the probe gives up. stat and getconf are looked up on PATH, since not every system
// has them in /usr/bin, with the usual directories added for a launcher that narrowed PATH.
//
// The stubs are defined with `function name {`:
// in the `name() {` form an alias of the same name (`alias claude="claude --…"`, common in ~/.zshrc) is expanded first
// and the whole script fails to parse. Output: "<marker> base" and the shell's environment before (NUL-separated
// KEY=VALUE on one line), "<marker> agent <name>", "<marker> arg <arg>" lines, then "<marker> env" and the environment
// the agent got. Only what the launcher changed counts: the node's own environment (a claude it runs in, a gateway
// exported in ~/.zshrc for everything) is not the launcher's.
//
// The script runs in the login shell: zsh, but bash on machines without zsh and Git Bash on Windows, so it is written
// for both: printf rather than zsh's print, the environment read line by line rather than with ${(f)…}, and a `;`
// before the `}` of every one-line function, which bash requires (#1386).
func LauncherProbeScript(name, command string) string {
	return LauncherProbeEnv + fmt.Sprintf(`
__jp_report() {
  printf '%%s\n' "%[1]s ${__jp_kind:-agent} $1"; shift
  local a; for a in "$@"; do printf '%%s\n' "%[1]s arg $a"; done
  printf '%%s' "%[1]s env "; __jp_env; printf '\n'
  exit 0
}
function __jp_tool { /usr/bin/env PATH="$PATH:/usr/bin:/bin" "$@"; }
function __jp_out { __jp_id=; { __jp_id=$(__jp_tool stat -c '%%d:%%i' - <&3 2>/dev/null || __jp_tool stat -f '%%d:%%i' <&3 2>/dev/null); } 3>&1; }
function __jp_own {
  local f
  f=$(
    if [ -n "${__jp_p-}" ]; then __jp_d=$(__jp_tool getconf PATH 2>/dev/null); PATH=${__jp_d:-/usr/bin:/bin:/usr/sbin:/sbin}; fi
    if [ -n "${ZSH_VERSION-}" ]; then whence -p "$1"; else type -P "$1"; fi
  )
  if [ -z "$f" ]; then
    if [ -n "${__jp_p-}" ]; then return 127; fi
    builtin command "${__jp_all[@]}"; return
  fi
  __jp_out
  if [ -z "$__jp_id" ] || [ "$__jp_id" != "$__jp_stdout" ]; then return 1; fi
  shift
  local __jp_kind=file; __jp_report "$f" "$@"
}
function claude { __jp_report claude "$@"; }
function codex { __jp_report codex "$@"; }
function traex { __jp_report traex "$@"; }
function dsh { __jp_report dsh "$@"; }
function agy { __jp_report agy "$@"; }
function omp { __jp_report omp "$@"; }
function command {
  local __jp_all __jp_p
  __jp_all=("$@")
  __jp_p=
  while :; do
    case "$1" in
      command) __jp_p=; shift ;;
      --) shift; [ "$1" = command ] || break ;;
      -*[!p]*) break ;;
      -p*) __jp_p=1; shift ;;
      *) break ;;
    esac
  done
  case "$1" in
    claude|codex|traex|dsh|agy|omp) local w=$1; shift; __jp_report $w "$@" ;;
    env) shift; env "$@" ;;
    %[3]s) __jp_own "$@" ;;
    *) builtin command "${__jp_all[@]}" ;;
  esac
}
function env {
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -u) unset "$2"; shift 2 ;;
      -i|--) shift ;;
      *=*) export "$1"; shift ;;
      *) break ;;
    esac
  done
  case "${1-}" in
    claude|codex|traex|dsh|agy|omp) "$@" ;;
    %[3]s) local __jp_all __jp_p; __jp_all=("$@"); __jp_p=; __jp_own "$@" ;;
    *) "$@" ;;
  esac
}
%[4]s
__jp_file=
if [ -n "$ZSH_VERSION" ]; then
  case "$(whence -w %[3]s 2>/dev/null)" in *": command"|*": hashed") __jp_file=$(whence -p %[3]s 2>/dev/null) ;; esac
elif [ "$(type -t %[3]s 2>/dev/null)" = file ]; then
  __jp_file=$(type -P %[3]s 2>/dev/null)
fi
if [ -n "$__jp_file" ]; then printf '%%s\n' "%[1]s file $__jp_file"; exit 0; fi
# Only a completed lookup can answer unseen; startup and launcher failures must keep their exit status.
if ! builtin command -v %[3]s >/dev/null 2>&1; then exit 0; fi
__jp_out; __jp_stdout=$__jp_id
( %[2]s ) </dev/null
`, LauncherProbeMarker, command, name, LauncherProbeShellEnv)
}

// ParseLauncherProbe reads a probe's report: the agent reached ("" for none), or the file reported instead of running;
// the arguments; the variables the launcher changed (env) over the shell's (shell, nil when it was not seen); and the
// shell's variables it took away (unset, sorted). called: a launcher's function forwarded to the file, so args, env and
// unset are what it passed (no arguments is an answer too); otherwise a file has none.
func ParseLauncherProbe(out string) (agent, file string, args []string, env, shell map[string]string, unset []string, called bool) {
	env = map[string]string{}
	base := map[string]string{}
	pairs := func(s string, into map[string]string) {
		for _, kv := range strings.Split(s, "\x00") {
			if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
				into[k] = v
			}
		}
	}
	envSeen := false
	restart := func() { // a file's report and what follows or precedes it are different calls: the last one stands
		agent, file, args, envSeen = "", "", nil, false
		clear(env)
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		line := sc.Text()
		rest, ok := strings.CutPrefix(line, LauncherProbeMarker+" ")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(rest, "agent "):
			if file != "" { // the agent reached after a call of the launcher's own name in a subshell
				restart()
			}
			agent = strings.TrimPrefix(rest, "agent ")
		case strings.HasPrefix(rest, "arg "):
			args = append(args, strings.TrimPrefix(rest, "arg "))
		case strings.HasPrefix(rest, "base "):
			pairs(strings.TrimPrefix(rest, "base "), base)
			shell = base
		case strings.HasPrefix(rest, "env "):
			pairs(strings.TrimPrefix(rest, "env "), env)
			envSeen = true
		case strings.HasPrefix(rest, "file "):
			restart()
			file = strings.TrimPrefix(rest, "file ")
		}
	}
	if envSeen {
		for k := range base {
			if _, ok := env[k]; !ok {
				unset = append(unset, k)
			}
		}
		sort.Strings(unset)
	}
	for k, v := range env {
		if old, ok := base[k]; ok && old == v {
			delete(env, k) // the shell had it already
		}
	}
	return agent, file, args, env, shell, unset, file != "" && envSeen
}
