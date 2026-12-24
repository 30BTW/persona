package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PushGradingKey is the canonical persona_settings key for the hub's push-grading switch.
const PushGradingKey = "notifications.low_distraction"

// PushGradingMeta returns the title, about prose, and value hint for notifications.low_distraction.
func PushGradingMeta(lang i18n.Lang) (title, about, value string) {
	return i18n.T(lang, "hub-self_settings_lnmode.title"),
		"low-distraction mode for every device of the owner (Settings › Notifications; the hub's push grading switch, " +
			"GET /api/v1/push/ln-mode). On (the default): only what needs the owner rings " +
			"(questions, plan and tool approvals, decisions only they can make, owner-subscribed or owner-requested reminders, " +
			"and P0 alerts); routine progress/work updates (including unrequested main-conversation notify_user), task results, " +
			"\"Please verify\" asks, and failures wait in the notification list / briefing / Held pushes, and finished Agent " +
			"turns are silent. Off: only the decision-rights gate runs for notify_user/phone_notify while other pushes deliver " +
			"without grading. Ask the owner before proposing a change; never toggle it just to quiet one task",
		"true or false"
}

// PushGradingSet validates and prepares a phone-confirmed push-grading change.
func PushGradingSet(
	userLang func() i18n.Lang,
	read func() bool,
	write func(context.Context, bool) error,
) func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error) {
	return func(_ context.Context, v json.RawMessage) (string, func(context.Context) (string, error), error) {
		var on bool
		if err := json.Unmarshal(v, &on); err != nil {
			return "", nil, errors.New("value must be true or false")
		}
		l := userLang()
		before := read()
		if on == before {
			return fmt.Sprintf("%s is already %v: nothing changed.", PushGradingKey, on), nil, nil
		}
		word := map[bool]string{true: "hub-self_settings_lnmode.on", false: "hub-self_settings_lnmode.off"}
		what := map[bool]string{true: "hub-self_settings_lnmode.when_on", false: "hub-self_settings_lnmode.when_off"}
		summary := i18n.T(l, "hub-self_settings_lnmode.change",
			i18n.Args{"before": i18n.T(l, word[before]), "after": i18n.T(l, word[on]), "what": i18n.T(l, what[on])})
		apply := func(ctx context.Context) (string, error) {
			if err := write(ctx, on); err != nil {
				return "", err
			}
			return fmt.Sprintf("%s is %v for every device from now on (Settings › Notifications shows it).", PushGradingKey, on), nil
		}
		return summary, apply, nil
	}
}

// HubSelfSettingSpecs builds the three scalar Hub self-setting specs (push grading, account language, manual read).
func HubSelfSettingSpecs(
	userLang func() i18n.Lang,
	pushOn func() bool,
	setPush func(context.Context, bool) error,
	readLang func(context.Context) (i18n.Lang, bool, error),
	setLang func(context.Context, i18n.Lang) (bool, error),
	onLangChanged func(),
	readManual func(context.Context) (bool, error),
	setManual func(context.Context, bool) error,
	add func(key, title, about, value string, get func(context.Context) (string, error), set func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)),
) {
	lang := userLang()
	if pushOn != nil && setPush != nil {
		t, a, v := PushGradingMeta(lang)
		add(PushGradingKey, t, a, v, func(context.Context) (string, error) { return fmt.Sprint(pushOn()), nil }, PushGradingSet(userLang, pushOn, setPush))
	}
	if readLang != nil && setLang != nil {
		t, a, v := AccountLanguageMeta(lang)
		add("account.language", t, a, v, AccountLanguageGet(readLang), AccountLanguageSet(userLang, readLang, setLang, onLangChanged))
	}
	if readManual != nil && setManual != nil {
		t, a, v := ManualReadMeta(lang)
		add("sessions.manual_read", t, a, v, ManualReadGet(readManual), ManualReadSet(userLang, readManual, setManual))
	}
}

// AccountLanguageSetting builds the meta, get, and set closures for account.language in one call.
func AccountLanguageSetting(
	userLang func() i18n.Lang,
	read func(context.Context) (i18n.Lang, bool, error),
	write func(context.Context, i18n.Lang) (bool, error),
	onChanged func(),
) (title, about, value string, get func(context.Context) (string, error), set func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)) {
	title, about, value = AccountLanguageMeta(userLang())
	return title, about, value, AccountLanguageGet(read), AccountLanguageSet(userLang, read, write, onChanged)
}

// AccountLanguageMeta returns the title, about prose, and value hint for account.language.
func AccountLanguageMeta(lang i18n.Lang) (title, about, value string) {
	return i18n.T(lang, "hub-self_settings.title_account_language"),
		"account-wide language for Persona assistant instructions and server notices (Settings › General › Account language, GET/PUT /api/v1/settings/account-language)",
		`"en", "zh-Hans", or "ja"`
}

// AccountLanguageGet reads the current Hub account-wide language for persona_settings.
func AccountLanguageGet(read func(context.Context) (i18n.Lang, bool, error)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		lang, _, err := read(ctx)
		return string(lang), err
	}
}

// AccountLanguageSet validates and prepares a phone-confirmed account-language change.
func AccountLanguageSet(
	userLang func() i18n.Lang,
	read func(context.Context) (i18n.Lang, bool, error),
	write func(context.Context, i18n.Lang) (bool, error),
	onChanged func(),
) func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error) {
	return func(ctx context.Context, v json.RawMessage) (string, func(context.Context) (string, error), error) {
		var raw string
		if err := json.Unmarshal(v, &raw); err != nil {
			return "", nil, errors.New(`value must be "en", "zh-Hans", or "ja"`)
		}
		next := i18n.Lang(strings.TrimSpace(raw))
		if !i18n.Valid(next) {
			return "", nil, errors.New(`value must be "en", "zh-Hans", or "ja"`)
		}
		before, configured, err := read(ctx)
		if err != nil {
			return "", nil, err
		}
		if configured && before == next {
			return fmt.Sprintf("account.language is already %s: nothing changed.", next), nil, nil
		}
		l := userLang()
		summary := i18n.T(l, "hub-self_settings.change_account_language", i18n.Args{"before": string(before), "after": string(next)})
		apply := func(ctx context.Context) (string, error) {
			changed, err := write(ctx, next)
			if err != nil {
				return "", err
			}
			if changed && onChanged != nil {
				onChanged()
			}
			return fmt.Sprintf("account.language is %s from now on.", next), nil
		}
		return summary, apply, nil
	}
}

// ManualReadMeta returns the title, about prose, and value hint for sessions.manual_read.
func ManualReadMeta(lang i18n.Lang) (title, about, value string) {
	return i18n.T(lang, "hub-self_settings.title_manual_read"),
		"manual mark-as-read across sessions (Settings › Hub, GET/PUT /api/v1/read-settings). False (default) marks sessions read automatically when opened.",
		"true or false"
}

// ManualReadGet reads the Hub manual mark-as-read setting for persona_settings.
func ManualReadGet(read func(context.Context) (bool, error)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		manual, err := read(ctx)
		return fmt.Sprint(manual), err
	}
}

// ManualReadSet validates and prepares a phone-confirmed manual mark-as-read change.
func ManualReadSet(
	userLang func() i18n.Lang,
	read func(context.Context) (bool, error),
	write func(context.Context, bool) error,
) func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error) {
	return func(ctx context.Context, v json.RawMessage) (string, func(context.Context) (string, error), error) {
		var next bool
		if err := json.Unmarshal(v, &next); err != nil {
			return "", nil, errors.New("value must be true or false")
		}
		before, err := read(ctx)
		if err != nil {
			return "", nil, err
		}
		if before == next {
			return fmt.Sprintf("sessions.manual_read is already %v: nothing changed.", next), nil, nil
		}
		l := userLang()
		summary := i18n.T(l, "hub-self_settings.change_manual_read", i18n.Args{"before": fmt.Sprint(before), "after": fmt.Sprint(next)})
		apply := func(ctx context.Context) (string, error) {
			if err := write(ctx, next); err != nil {
				return "", err
			}
			return fmt.Sprintf("sessions.manual_read is %v from now on.", next), nil
		}
		return summary, apply, nil
	}
}

// BlockedClaudeDirsMeta returns the title, about prose, and value hint for agents.blocked_claude_dirs.
func BlockedClaudeDirsMeta(lang i18n.Lang) (title, about, value string) {
	return i18n.T(lang, "hub-self_settings_claudedirs.title"),
		"per machine, Claude Code config directories (CLAUDE_CONFIG_DIR) whose sessions are kept out of Agents: " +
			"not scanned, not remembered, their sessions not listed (for automations that run claude with a directory of " +
			"their own). get lists each machine's directories and patterns",
		`add: {"machine": machine id, "pattern": a path or glob starting with / or ~/ (~ is that machine's home) or, on Windows, ` +
			`with a drive or share (C:\…, \\server\share\…), e.g. "~/.automation/*"}; remove: "<machine id>:<pattern>"`
}

// BlockedCodexDirsMeta returns the title, about prose, and value hint for agents.blocked_codex_dirs.
func BlockedCodexDirsMeta(lang i18n.Lang) (title, about, value string) {
	return i18n.T(lang, "hub-self_settings_codexdirs.title"),
		"per machine, Codex home directories (CODEX_HOME) kept out of Agents: " +
			"not discovered, not remembered in codex_inventory, not hooked, not scanned with sqlite3, their sessions not listed " +
			"(for automations that run codex with ephemeral CODEX_HOME directories). get lists each machine's directories and patterns",
		`add: {"machine": machine id, "pattern": a path or glob starting with /, ~/ or * (~ is that machine's home) or, on ` +
			`Windows, with a drive or share (C:\…, \\server\share\…), e.g. "~/multica_workspaces_*/**/codex-home"}; remove: "<machine id>:<pattern>"`
}

// SettingComputerName is how a settings card names a computer: its name, or a short form of its id when it has none.
func SettingComputerName(id, name string) string {
	if name == id {
		return textfmt.Clip(name, 12)
	}
	return name
}
