package modelpool

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
)

// This file owns the pure decision / parsing cores extracted from the node's modes.go: argv flag reads, mode and
// effort validation, Codex policy reverse-mapping, TUI footer/prompt parsing, draft clipping, and the /effort picker
// and outcome parsers. The node keeps the Node-coupled orchestration, the mutable processArgv lookup, the rpc/i18n
// refusal construction and the package vars shared with other node files; its modes.go functions are thin delegators.

// EffortAuto is the model's own default effort level (Claude Code 2.1.316). It is not a level --effort takes and
// has no picker slot; only `/effort auto` knows it.
const EffortAuto = "auto"

// ArgsCanBypass reports whether the arguments name a flag that puts bypassPermissions in the shift+tab cycle:
// --dangerously-skip-permissions, --allow-dangerously-skip-permissions or --permission-mode bypassPermissions,
// before a "--" (what follows it is the prompt).
func ArgsCanBypass(args []string) bool { return claude.ArgsCanBypass(args) }

// ProcessCanBypass reports whether pid's command line carries a bypass flag.
func ProcessCanBypass(pid int, argvOf func(int) ([]string, error)) bool {
	if pid <= 0 || argvOf == nil {
		return false
	}
	args, err := argvOf(pid)
	return err == nil && ArgsCanBypass(args)
}

// argsPermissionMode returns the starting permission mode passed before "--" in a process's arguments, or "".
// Explicit --permission-mode takes precedence over --dangerously-skip-permissions; --allow-dangerously-skip-permissions
// only enables bypass in the shift+tab cycle and does not imply starting in bypassPermissions.
func argsPermissionMode(args []string) string { return claude.ArgsPermissionMode(args) }

// IsClaudeEffort reports whether effort is in the closed Claude effort vocabulary (including EffortAuto).
func IsClaudeEffort(effort string) bool { return slices.Contains(assistantEffortLevels, effort) }

// ValidateModeEffort validates a mode / effort against the closed Claude permission-mode and effort vocabularies
// (including EffortAuto). It returns the same plain errors the node's validModes produced before wrapping them in a
// coded refusal.
func ValidateModeEffort(mode, effort string) error {
	if mode != "" && !slices.Contains(proto.PermissionModes, mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if effort != "" && !slices.Contains(assistantEffortLevels, effort) {
		return fmt.Errorf("unknown effort level %q", effort)
	}
	return nil
}

// ValidateModesForAgent validates a start's mode / effort against the launcher's agent family: a Codex start takes
// Codex's own effort list (ultra included, proto.CodexEffortLevels); TRAE CLI uses the same vocabulary without auto.
// The node resolves its launcher name to an agent family before calling, because the name-to-family rule lives in
// agentexec.
func ValidateModesForAgent(agentType, mode, effort string) error {
	if mode != "" && !slices.Contains(proto.PermissionModes, mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if !agentdesc.EffortSupported(agentType, effort) {
		return fmt.Errorf("unknown effort level %q", effort)
	}
	return nil
}

// ModeFlags builds the claude flags starting a session with a mode / effort (values already validated).
func ModeFlags(mode, effort string) string {
	var b strings.Builder
	if mode != "" {
		b.WriteString(" --permission-mode " + mode)
	}
	if effort != "" && effort != EffortAuto { // no flag is the model's default
		b.WriteString(" --effort " + effort)
	}
	return b.String()
}

// ModeFromCodex reads the app's mode back from what an assistant's Codex turn ran with (codexPolicy in reverse), so
// it survives a node restart. acceptEdits runs like default and reads back as default. The approval/sandbox pairs
// are the same table the node's codexCapabilitySpec resolves; this core owns the reverse read so it is testable
// without the node subtree.
func ModeFromCodex(approval, sandbox string) string {
	// Older assistant turns used node-approved untrusted requests for full access and read-only plan mode.
	if approval == "untrusted" && sandbox == "danger-full-access" {
		return proto.ModeBypass
	}
	if approval == "untrusted" && sandbox == "read-only" {
		return proto.ModePlan
	}
	for _, mode := range []string{"default", "auto", proto.ModePlan, proto.ModeBypass} {
		if a, s := codexPolicyPair(mode); a == approval && s == sandbox {
			return mode
		}
	}
	return ""
}

// codexPolicyPair is the thread approval / sandbox pair codexPolicy yields for a Persona mode.
func codexPolicyPair(mode string) (approval, sandbox string) {
	switch mode {
	case proto.ModePlan:
		return "never", "read-only"
	case "auto":
		return "on-request", "workspace-write"
	case proto.ModeBypass:
		return "never", "danger-full-access"
	default: // "default" and the legacy acceptEdits vocabulary
		return "untrusted", "workspace-write"
	}
}

// TuiComposerVisible reports whether the input box's bottom rule is visible, even when a draft or dialog hides the
// idle hint that would identify a specific mode.
func TuiComposerVisible(screenText string) bool { return claude.TuiComposerVisible(screenText) }

// tuiPromptingScreen reports a visible composer without a recognized bypass or plan mode. Other screens, including a
// status panel that exposes no current mode, do not override transcript evidence.
func tuiPromptingScreen(text string) bool { return claude.TuiPromptingScreen(text) }

// TuiMode reads the permission mode off the TUI's footer: the lines under the input box's bottom rule.
func TuiMode(screenText string) string { return claude.TuiMode(screenText) }

// ClipDraft is a box's text as a refusal names it: its first 200 characters.
func ClipDraft(text string) string {
	if r := []rune(text); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return text
}

// InputDraftRefusalKey returns the i18n key for a draft refusal: rpc-errors.<what>_input_draft, with the _plain
// suffix when the box was read without colors and not probed (Claude's grey suggestion counts too). The unclear
// variant uses rpc-errors.input_box_unclear and is composed by the node caller.
func InputDraftRefusalKey(what string, plain bool) string {
	key := "rpc-errors." + what + "_input_draft"
	if plain {
		key += "_plain"
	}
	return key
}

// effortPickerLevels are the slots of the /effort picker, left to right.
var effortPickerLevels = proto.EffortLevels

// EffortPickerKeys moves the /effort picker from wherever it opened to a level: all the way left, then right.
// From the left end (low) one stop right per level; the slider has stops past max (ultracode), so 6 lefts reach low.
func EffortPickerKeys(effort string) []string {
	return pickerKeys(effortPickerLevels, effort)
}

// The actual slider may skip xhigh or stop at high. A narrow terminal can
// truncate every label; use the legacy walk only without a readable row.
func pickerLevels(text string) []string {
	if i := strings.LastIndex(text, "Effort"); i >= 0 {
		text = text[i:]
	}
	var levels []string
	for _, word := range strings.Fields(text) {
		if slices.Contains(effortPickerLevels, word) && !slices.Contains(levels, word) {
			levels = append(levels, word)
		}
	}
	if len(levels) >= 3 && slices.Equal(levels[:3], effortPickerLevels[:3]) {
		return levels
	}
	return effortPickerLevels
}

func pickerKeys(levels []string, effort string) []string {
	keys := []string{"left", "left", "left", "left", "left", "left"}
	for range slices.Index(levels, effort) {
		keys = append(keys, "right")
	}
	return keys
}

// EffortSliderTitleRe and EffortSliderFooterRe are the 2.1.330 slider heading/footer rules. The node keeps its own
// copies of the same literals for the picker's close-watcher (this package may not import node), matching the
// split already used for the classification regexes in classify.go.
var (
	effortSliderTitleRe  = lazyre.New(`(?m)^[\t ]*Effort[\t ]*\r?$`)
	effortSliderFooterRe = lazyre.New(`(?i)^←/→ (?:to )?adjust · (?:(s) (?:to )?use this session only · enter (?:to )?save|enter (?:to )?use this session only) · esc(?:ape)? (?:to )?cancel$`)
)

// effortSliderConfirmKey returns the session-only key from the active slider footer introduced in 2.1.330.
// It returns an empty string when the heading or footer is missing. Joining fields handles narrow panes.
func effortSliderConfirmKey(screenText string) string {
	start := strings.LastIndex(screenText, "←/→")
	if start < 0 || !effortSliderTitleRe.MatchString(screenText[:start]) {
		return ""
	}
	match := effortSliderFooterRe.FindStringSubmatch(strings.Join(strings.Fields(screenText[start:]), " "))
	if match == nil {
		return ""
	}
	if match[1] != "" {
		return "s"
	}
	return "enter"
}

// EffortPickerShown reports whether the bottom of a plain screen is Claude Code's /effort picker: its "Effort" heading
// above the "←/→ to adjust … Esc to cancel" footer (whatever the confirm keys between, which change with the version
// and the level), with only blank lines or rules under that footer. A footer in the scrollback with the input box
// under it does not count, so a picker that already closed is never closed again.
func EffortPickerShown(s string) bool {
	i := strings.LastIndex(s, "←/→")
	if i < 0 || !effortSliderTitleRe.MatchString(s[:i]) {
		return false
	}
	tail := strings.ToLower(s[i:])
	j := strings.LastIndex(tail, "cancel")
	if j < 0 || !strings.Contains(tail[:j], "adjust") || !strings.Contains(tail[:j], "esc") {
		return false
	}
	for _, l := range strings.Split(tail[j+len("cancel"):], "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "─") {
			return false
		}
	}
	return true
}

// effortPicker says which /effort picker is on screen: "list" and "session-slider" confirm for this session with "s",
// "slider" with Enter; "" is none. Claude Code 2.1.330's slider footer says "s to use this session only" where Enter
// would save the level as the default, and Enter itself says "use this session only" when that is all it does (no
// "s" then). A narrow pane wraps the footer, so it is read with the lines joined.
func effortPicker(screenText string) string {
	// Narrow panes can put the workspace name in a rule under the footer.
	// Only skip that final rule, never a question or a new input box.
	screenText = strings.TrimSpace(screenText)
	if i := strings.LastIndexByte(screenText, '\n'); i >= 0 && strings.HasPrefix(strings.TrimSpace(screenText[i+1:]), "──") {
		screenText = screenText[:i]
	}
	switch effortSliderConfirmKey(screenText) {
	case "s":
		return "session-slider"
	case "enter":
		return "slider"
	}

	flat := strings.Join(strings.Fields(screenText), " ")
	switch {
	case strings.Contains(strings.ToLower(flat), "effort") && (strings.HasSuffix(flat, "for this session only · Esc to cancel") || strings.HasSuffix(flat, "for this session only (s)")):
		return "list"
	case strings.Contains(flat, "Effort") && strings.Contains(flat, "adjust") && strings.HasSuffix(flat, "Enter to confirm · Esc to cancel"):
		return "slider"
	}
	return ""
}

// effortStatusRe matches Claude's effort indicator above the input box, even if the result text scrolled off.
var effortAckRe = lazyre.New(`effort level to (low|medium|high|xhigh|max)\b`)
var effortStatusRe = lazyre.New(`(?m)^[\t ]*[○◐●◉◈][\t ]+(low|medium|high|xhigh|max)[\t ]+·[\t ]+/effort[\t ]*\r?$`)

// EffortOutcome reads what Claude Code printed once the picker closed. An effort set in the environment
// (CLAUDE_CODE_EFFORT_LEVEL: the env block of Claude's settings.json, or a launcher) wins over the session's: say so
// instead of claiming it changed. Auto lands on whichever level is the model's default, so any level counts.
func EffortOutcome(screenText, effort string) error {
	flat := strings.Join(strings.Fields(screenText), " ")
	if i := strings.LastIndex(flat, "CLAUDE_CODE_EFFORT_LEVEL="); i >= 0 {
		fields := strings.Fields(flat[i+len("CLAUDE_CODE_EFFORT_LEVEL="):])
		if len(fields) == 0 {
			return i18n.ErrEnglish("assistant-models.err_effort_unsupported")
		}
		v := strings.TrimRight(fields[0], ".,;:")
		if v != effort && strings.Contains(flat[i:], "overrides") {
			if !slices.Contains(effortPickerLevels, v) {
				return i18n.ErrEnglish("assistant-models.err_effort_unsupported")
			}
			return fmt.Errorf("这台电脑设了 CLAUDE_CODE_EFFORT_LEVEL=%s（Claude 的 settings.json 的 env 或启动器里），它优先于会话里改的值，要改得先去掉它", v)
		}
	}
	// A new CLI acknowledgement may appear below the previous footer (or
	// a newer footer below an older acknowledgement). Trust the last one.
	acks := effortAckRe.FindAllStringSubmatchIndex(screenText, -1)
	statuses := effortStatusRe.FindAllStringSubmatchIndex(screenText, -1)
	var last []int
	if len(acks) != 0 {
		last = acks[len(acks)-1]
	}
	if len(statuses) != 0 && (last == nil || statuses[len(statuses)-1][0] > last[0]) {
		last = statuses[len(statuses)-1]
	}
	if last != nil {
		if effort == EffortAuto || screenText[last[2]:last[3]] == effort {
			return nil
		}
		return i18n.ErrEnglish("assistant-models.err_effort_unsupported")
	}
	return fmt.Errorf("思考强度可能没改成 %s，请在终端里确认", effort)
}
