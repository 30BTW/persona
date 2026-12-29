package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/compat"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/secgate"
)

// The agents Persona starts get Persona's extension skills (such as the official office extension's persona-office)
// as a plugin in the node's own directory, loaded for that session only (claude --plugin-dir), like its --settings and
// --mcp-config: nothing goes into the machine's Claude or Codex skills, so sessions the user starts themselves are left
// as they are. The assistant gets them in its directory instead (assistantskills.Sync).

// pluginMinVersion is the first Claude Code taken to know --plugin-dir: an older one would refuse to start over it,
// so it starts without the skills.
var pluginMinVersion = [3]int{2, 1, 0}

// pluginRoot is the node's agent-plugin directory, which holds the plugin by version (assistantskills.WritePlugin).
func (n *Node) pluginRoot() string { return filepath.Join(n.dir, agentPluginGroup) }

// pluginDir is the current version of the plugin, what a start or a resume passes to --plugin-dir: a session keeps the
// version it started with, its skills and the path its no-ask rule names, while a newer node writes the next one beside
// it (#16265).
func (n *Node) pluginDir() string { return assistantskills.PluginPath(n.pluginRoot()) }

// A built-in skill's script runs without a card on the phone: the start allows exactly `sh <its script> …`, at the
// absolute path the node itself wrote it to (--allowedTools: Claude Code's own rule, for that session only, added to
// whatever settings the launcher brings). Which scripts is one table (assistantskills builtinRules), and a rule is
// issued only while the copy there is still the node's own, a directory and not a link with the bytes this binary
// carries (assistantskills.NoAskScripts): a user's skill of the same name linked over the built-in, or an edited copy,
// gets no rule and asks like any other command (#16265). Not a pattern: a wildcard script path would also let through
// a script of that name the agent wrote in its own directory (acceptEdits writes there without asking) — tested, it ran
// (#1300). Nor the skill's allowed-tools: that makes starting the skill itself a permission request, and a static
// SKILL.md cannot name the node's path. Claude Code splits `a; b` and `a && b` and asks for every part, and does not
// write under .claude/ without asking, so the assistant's copy cannot be changed behind the rule either.
func noAskRule(script string) string { return "Bash(sh " + script + " *)" }

// noAskProgramRule is the no-ask rule of a granted program (assistantskills.NoAskAssistantPrograms,
// NoAskPluginPrograms): run as it is, by its exact path, with no shell in between.
func noAskProgramRule(program string) string { return "Bash(" + program + " *)" }

// noAskRules are the no-ask rules for the built-in skills the node wrote into skills.
func noAskRules(skills string) []string {
	var out []string
	for _, script := range assistantskills.NoAskScripts(skills) {
		out = append(out, noAskRule(script))
	}
	return out
}

// agentAllowedTools is the --allowedTools of a Claude Agent Persona starts or resumes (claudeCommandLine): its own
// Persona tools (assistantwire.AgentOwnTools, #4966) under the built-in namespace, and with
// the plugin its built-in skills' no-ask scripts and the granted programs of a granted extension skill. Like those
// rules it is Claude Code's own rule for that process only: sessions the user starts themselves, the machine's
// Claude settings and every other tool or MCP server are left as they are, and a deny rule of the user's still
// wins. The phone's tools, the connectors' and dispatch keep their card.
func (n *Node) agentAllowedTools(plugins bool) string {
	dir := ""
	if plugins {
		dir = n.pluginDir()
	}
	return n.agentAllowedToolsWith(dir)
}

// agentAllowedToolsWith is agentAllowedTools for the plugin version at dir ("" for none): a start reads the version
// once and names the same one in --allowedTools and --plugin-dir, though a new version may be written meanwhile.
func (n *Node) agentAllowedToolsWith(plugin string) string {
	tools := compat.MCPAllowedToolNames(assistantwire.AgentOwnTools)
	if plugin != "" {
		tools = append(tools, noAskRules(filepath.Join(plugin, "skills"))...)
		for _, p := range assistantskills.NoAskPluginPrograms(plugin) {
			tools = append(tools, noAskProgramRule(p))
		}
	}
	return strings.Join(tools, ",")
}

// assistantTools are the assistant's --allowedTools: Persona's tools, its copy of the built-in skills' no-ask scripts,
// and the granted programs of its copy of a granted extension skill.
func (n *Node) assistantTools() string {
	tools := []string{assistantAllowedTools}
	tools = append(tools, noAskRules(n.assistantSkillsDir())...)
	for _, p := range assistantskills.NoAskAssistantPrograms(n.assistantSkillsDir()) {
		tools = append(tools, noAskProgramRule(p))
	}
	return strings.Join(tools, ",")
}

// assistantSkillsDir is the main assistant's Claude skills, where Sync copies the built-in ones.
func (n *Node) assistantSkillsDir() string {
	return filepath.Join(identity.AssistantDir(n.home), ".claude", "skills")
}

// claudeLoadsPlugins says whether this machine's claude takes --plugin-dir; not when its version is not known.
func (n *Node) claudeLoadsPlugins(ctx context.Context) bool {
	return ctx.Value(claudePluginsChecked{}) != nil || versionAtLeast(n.claudeVersionForStart(ctx, (*claude.VersionCache).Get), pluginMinVersion)
}

// claudeNativeHookArgs reports whether plugin hooks for this start may use native command+args (>=2.1.150 or Windows).
func (n *Node) claudeNativeHookArgs(ctx context.Context) bool {
	if v, ok := ctx.Value(claudePluginsChecked{}).(string); ok {
		return secgate.UseNativePluginHooks(runtime.GOOS, v)
	}
	return secgate.UseNativePluginHooks(runtime.GOOS, n.claudeVersionForStart(ctx, (*claude.VersionCache).Get))
}

type claudePluginsChecked struct{}

func (n *Node) claudeVersionForStart(ctx context.Context, ask func(*claude.VersionCache, context.Context, func(context.Context) string) string) string {
	cache, read := &n.claudeV, claudeVersionOf
	if nativeHerdrCoreHost(n.startKind(ctx)) {
		cache, read = &n.claudeNativeV, herdrCoreClaudeVersionOf
	}
	return ask(&cache.last, ctx, read)
}

// claudeVersionCache is claude's version as last asked (asking runs a login shell): at each hello, and by a start when
// it is out of date (claude.VersionCache).
type claudeVersionCache struct{ last claude.VersionCache }

// claudeVersionOf is how the version is asked (tests replace it).
var claudeVersionOf = claudeVersion

// herdrCoreClaudeVersionOf is the native executable probe; tests replace it.
var herdrCoreClaudeVersionOf = herdrCoreClaudeVersion

func (c *claudeVersionCache) set(v string) string { return c.last.Set(v) }

func (c *claudeVersionCache) get(ctx context.Context) string { return c.last.Get(ctx, claudeVersionOf) }

// cached returns the last observed Claude Code version without shelling out.
func (c *claudeVersionCache) cached() string { return c.last.Cached() }

// versionAtLeast says whether version v ("2.1.318", "2.1.0-beta") is min or later; false when it is not one.
// The parser lives in termhost.VersionAtLeast (shared with the terminal speed gate).
func versionAtLeast(v string, min [3]int) bool { return termhost.VersionAtLeast(v, min) }
