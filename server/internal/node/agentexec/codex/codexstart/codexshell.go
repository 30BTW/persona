package codexstart

import "runtime"

// AssistantPathPrelude restores the managed command bin after shell startup
// files, which may replace PATH. It is a no-op for ordinary Agent sessions.
const AssistantPathPrelude = `if [[ -n "${PERSONA_ASSISTANT_BIN:-}" ]]; then
  export PATH="$PERSONA_ASSISTANT_BIN${PATH:+:$PATH}"
fi
`

// CodexShell runs the launcher with `codex` turned into `codex <its flags>
// <sub> <ours>`: the launcher's function sets what it sets (env, -c
// model_provider, -m ...) exactly as when it starts the TUI. Use alias-safe
// definitions and calls: zsh expands aliases while parsing the script.
func CodexShell(launcher, sub string) string {
	if runtime.GOOS == "windows" {
		if sub != "" {
			return PowerShellCodexPrelude + launcher + " " + sub
		}
		return PowerShellCodexPrelude + launcher
	}
	tail := `"${__persona_args[@]}"`
	if sub != "" {
		tail = sub + ` "${__persona_args[@]}"`
	}
	return AssistantPathPrelude + `__persona_args=("$@")
__persona_tail=(` + tail + `)
function __persona_has_tail {
  local __persona_n=${#__persona_tail[@]}
  if (( __persona_n == 0 || $# < __persona_n )); then
    return 1
  fi
  shift $(( $# - __persona_n ))
  local __persona_t
  for __persona_t in "${__persona_tail[@]}"; do
    if [[ "$1" != "$__persona_t" ]]; then
      return 1
    fi
    shift
  done
  return 0
}
function __persona_codex_path {
  if [[ -n "${ZSH_VERSION-}" ]]; then
    builtin whence -p codex 2>/dev/null
  else
    builtin type -P codex 2>/dev/null
  fi
}
function __persona_codex_run {
  local __persona_bin="${__persona_codex_bin:-codex}"
  if [[ -n "${PERSONA_MODEL_SOURCE_BIN-}" && -n "${PERSONA_MODEL_SOURCE_HOSTS-}" ]]; then
    if [[ -n "${__persona_codex_exec-}" ]]; then
      builtin exec "${PERSONA_MODEL_SOURCE_BIN}" model-source codex "$@"
    else
      "${PERSONA_MODEL_SOURCE_BIN}" model-source codex "$@"
    fi
  elif [[ -n "${__persona_codex_exec-}" ]]; then
    if [[ "$__persona_bin" == codex ]]; then
      local __persona_resolved="$(__persona_codex_path)"
      if [[ -n "$__persona_resolved" ]]; then
        builtin exec "$__persona_resolved" "$@"
      else
        builtin command codex "$@"
      fi
    else
      builtin exec "$__persona_bin" "$@"
    fi
  elif [[ "$__persona_bin" == codex ]]; then
    builtin command codex "$@"
  else
    builtin command "$__persona_bin" "$@"
  fi
}
function __persona_codex {
  if __persona_has_tail "$@"; then
    __persona_codex_run "$@"
  else
    __persona_codex_run "$@" ` + tail + `
  fi
}
if [[ -n "${ZSH_VERSION-}" ]] && (( $+functions[codex] )); then
  # Keep a user-defined codex() launcher intact while forwarding the subcommand and our arguments even when it execs a path directly.
  # Copy it through the functions table: functions -c needs zsh 5.8, and a subscript never expands aliases.
  functions[__persona_user_codex]=$functions[codex]
  function codex { __persona_user_codex "$@" ` + tail + `; }
elif [[ -n "${BASH_VERSION-}" ]] && builtin declare -F codex >/dev/null; then
  __persona_codex_def="$(builtin declare -f codex)"
  eval "__persona_user_codex${__persona_codex_def#codex}"
  function codex { __persona_user_codex "$@" ` + tail + `; }
else
  function codex { __persona_codex "$@"; }
fi
function command {
  if [[ "$1" == codex || "$1" == */codex ]]; then
    local __persona_codex_bin="$1"; shift; __persona_codex "$@"
  elif [[ "$1" == "--" && ( "$2" == codex || "$2" == */codex ) ]]; then
    local __persona_codex_bin="$2"; shift 2; __persona_codex "$@"
  elif [[ "$1" == -v && "$2" == codex && $# -eq 2 ]]; then
    __persona_codex_path
  else
    builtin command "$@"
  fi
}
function exec {
  if [[ "$1" == codex || "$1" == */codex ]]; then
    local __persona_codex_bin="$1" __persona_codex_exec=1; shift; __persona_codex "$@"
  elif [[ "$1" == "--" && ( "$2" == codex || "$2" == */codex ) ]]; then
    local __persona_codex_bin="$2" __persona_codex_exec=1; shift 2; __persona_codex "$@"
  else
    builtin exec "$@"
  fi
}
` + launcher
}

// PowerShellAssistantPathPrelude also applies to custom launchers that
// manage their own Codex command and model routing.
const PowerShellAssistantPathPrelude = `
if ($env:PERSONA_ASSISTANT_BIN) {
  $env:PATH = "$env:PERSONA_ASSISTANT_BIN;$env:PATH"
}
`

// PowerShellCodexPrelude routes a Codex launcher through the model-source
// binary on Windows, matching the POSIX wrapper above.
const PowerShellCodexPrelude = PowerShellAssistantPathPrelude + `if ($env:PERSONA_MODEL_SOURCE_BIN -and $env:PERSONA_MODEL_SOURCE_HOSTS) {
  $personaCodexCommand = Get-Command codex -ErrorAction SilentlyContinue
  if ($personaCodexCommand -and $personaCodexCommand.CommandType -eq 'Application') {
    function codex { & $env:PERSONA_MODEL_SOURCE_BIN model-source codex @args }
  }
  function codex.exe { & $env:PERSONA_MODEL_SOURCE_BIN model-source codex @args }
}
`
