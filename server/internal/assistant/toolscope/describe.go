package toolscope

import (
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_load_all_tools", modapi.Setting{Key: "assistant.load_all_tools", Meta: &modapi.SettingMeta{
		Title: "Load every Persona tool up front",
		About: "off (the default): only the Persona tools conversations use often are sent in full with every request; the " +
			"others are listed by name and loaded with ToolSearch when needed, which keeps every request smaller. on: every " +
			"Persona tool is sent in full with every request, as before. Applies at once: running conversations are sent their " +
			"new tool list and new ones start with it (a conversation on a computer whose Persona is older than tool refresh " +
			"keeps its tools until its process restarts)",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("title_tool_folding", modapi.Setting{Key: "assistant.tool_folding", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_tool_folding"),
		About: "off: the manager marks tools with the established core/leader loading rule and the tool reply is " +
			"unchanged. on (the default): the manager decides per conversation scene with the shared toolfold policy " +
			"(a small fixed core set per scene; coding Agents are marked too) and marks the reply with folding; the protocol " +
			"meta-tools (persona_tools_search / persona_tool_call) are advertised by personad mcp. " +
			"assistant.load_all_tools=true still forces every tool direct. Applies at once: running conversations are " +
			"sent their new tool list",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
	describe.Setting("title_tool_folding_sensitive", modapi.Setting{Key: "assistant.tool_folding_sensitive", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_tool_folding_sensitive"),
		About: "exclude (the default): high-sensitivity tools (privileged execution, credential stores, network operations, " +
			"desktop/device control, endpoint probing; an exact reviewed table, never name heuristics) are excluded by default " +
			"from unrelated scenes' tool lists, search and calls; Main and Leader fold " +
			"them but keep them discoverable, and an explicit allowlist can reopen a tool. fold: high-sensitivity tools are " +
			"only folded behind the discovery meta-tools. Orthogonal to assistant.tool_folding so it can be rolled back independently.",
		Value: "exclude or fold (default exclude)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "choice:exclude",
	}})
	describe.Setting("title_code_mode", modapi.Setting{Key: "assistant.code_mode", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_code_mode"),
		About: "off (the default): no code_exec aggregation tool is advertised. read: bounded scripts can call read-only tools. " +
			"write: scripts can request one serialized write or prepare one exact multi-item plan, with the original tool's " +
			"approval and audit path. primary: the same controlled write surface with the primary code-mode capability level. " +
			"Only an owner, non-guest conversation on the full tool set gets it. A write that needs a person returns pending " +
			"and ends the script. Applies from the next tool discovery.",
		Value: `"off", "read", "write" or "primary" (legacy true means "read", false/null means "off")`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:false",
	}})
	describe.Setting("", modapi.Setting{Key: settings.ToolSurfaceKey, Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-capabilities.tool_surface_title"),
		About: "load common Assistant tools first in the main chat and direction chats. Owner approval is required. An explicit manager.json value takes precedence",
		Value: `"legacy" (default) or "compact". Get reports the configured and effective modes`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "choice:legacy",
	}})
}
