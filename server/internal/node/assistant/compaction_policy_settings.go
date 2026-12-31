// Wave 12-2 compaction settings builder: the typed decision layer over the
// node-owned Claude settings document. The root adapter owns the untyped JSON
// map and its launcher-settings helpers; SettingsDoc exposes only the
// operations this builder needs, so no untyped string-keyed map appears here.
package assistant

import (
	"os"
	"strings"
)

// CompactionSettings is the projection of the node assistantCompaction shell
// the settings builder reads. It has no exported fields.
type CompactionSettings struct {
	ownSettings                                          string
	envEntries                                           []string
	toolSearchOff                                        bool
	cacheProxyBase, cacheProxyNoProxyUpper, noProxyLower string
	direct                                               bool
	profile, origin                                      string
	originKnown                                          bool
}

// NewCompactionSettings builds the settings projection. envEntries are the
// precomputed CompactPolicy environment lines (the root shell owns that
// value rule).
func NewCompactionSettings(ownSettings string, envEntries []string, toolSearchOff bool,
	cacheProxyBase, cacheProxyNoProxyUpper, cacheProxyNoProxyLower string,
	direct bool, profile, origin string, originKnown bool) CompactionSettings {
	return CompactionSettings{
		ownSettings: ownSettings, envEntries: envEntries, toolSearchOff: toolSearchOff,
		cacheProxyBase: cacheProxyBase, cacheProxyNoProxyUpper: cacheProxyNoProxyUpper,
		noProxyLower: cacheProxyNoProxyLower, direct: direct, profile: profile,
		origin: origin, originKnown: originKnown,
	}
}

// SettingsDoc is the mutable Claude settings JSON document. The node adapter
// keeps the untyped map and implements the JSON boundary.
type SettingsDoc interface {
	// EnsureEnv creates the env object when absent and attaches it.
	EnsureEnv()
	// SetEnv writes one string env entry.
	SetEnv(key, value string)
	// EnvString reports the raw env entry's string form and whether the key is
	// present (a present unsupported value reports ("", true)).
	EnvString(key string) (string, bool)
	// DisablePlugins ensures enabledPlugins and sets each name to false.
	DisablePlugins(names []string)
	// SetSkillOverrides ensures skillOverrides and sets each name to "off";
	// nil names leave the object empty but still attach it.
	SetSkillOverrides(names []string)
	// Delete removes a top-level key.
	Delete(key string)
	// SetString writes a top-level string key.
	SetString(key, value string)
	// UserSetup applies the user-profile instructions and skill projection.
	UserSetup(cwd, profile string)
	// Marshal serializes the document to JSON.
	Marshal() ([]byte, error)
}

// CompactionSettingsDeps is the Node/root surface the builder reads.
type CompactionSettingsDeps interface {
	// LoadSettings reads the base settings argument ("" yields an empty doc).
	LoadSettings(arg, cwd string) (SettingsDoc, error)
	// MergeOwnSettings merges the launcher's own --settings under the base doc.
	MergeOwnSettings(doc SettingsDoc, ownSettings, cwd string) error
	Origin(id string) string
	Visitor(id string) bool
	LocalMemoryOff(cwd string) bool
	ConversationMemoryDir(id, cwd string) string
	InboxOrigin() string
	AddNoProxy(base string, lookup func(string) string) (upper, lower string)
	Write(id string, b []byte) (string, error)
}

var disabledDevelopmentPlugins = []string{
	"feature-dev@claude-plugins-official", "frontend-design@claude-plugins-official",
	"mattpocock-skills@claude-plugins-official", "gopls-lsp@claude-plugins-official",
	"context7@claude-plugins-official", "claude-hud@claude-hud",
}

var disabledDevelopmentSkills = []string{
	"design", "doctor", "plugin-authoring", "ui-ux-pro-max",
}

// BuildCompactionSettings writes the merged settings document for one
// conversation and returns the written path.
func BuildCompactionSettings(d CompactionSettingsDeps, id, cwd, settings string, c CompactionSettings) (string, error) {
	doc, err := d.LoadSettings(settings, cwd)
	if err != nil {
		return "", err
	}
	// The launcher's own --settings goes under ours. A launcher that writes it to a temporary file for each start and
	// removes it when claude exits left the probe a path that is gone by now: there is nothing of its own to merge, the
	// start goes on with ours, and the launcher writes its file again when it runs claude.
	if err := d.MergeOwnSettings(doc, c.ownSettings, cwd); err != nil {
		return "", err
	}
	doc.EnsureEnv()
	for _, kv := range c.envEntries {
		k, v, _ := strings.Cut(kv, "=")
		doc.SetEnv(k, v)
	}
	if c.toolSearchOff { // the endpoint refused tool search: over the provider's, the launcher's and the user's (#10365)
		doc.SetEnv(toolSearchEnvName, "false")
	}
	if c.cacheProxyBase != "" {
		doc.SetEnv("ANTHROPIC_BASE_URL", c.cacheProxyBase)
		// The refresh replays only requests that declare a one-hour cache (cachewarm.Replay). Claude Code declares
		// one only for a subscriber or with this switch; on an API key or a gateway it sends a bare five-minute
		// ephemeral marker, so nothing was ever retained to refresh.
		doc.SetEnv(PromptCaching1hEnv, "1")
		upper, lower := c.cacheProxyNoProxyUpper, c.noProxyLower
		if upper == "" && lower == "" {
			upper, lower = d.AddNoProxy(loopbackNoProxyBase, func(k string) string {
				if v, ok := doc.EnvString(k); ok {
					return v
				}
				return os.Getenv(k)
			})
		}
		doc.SetEnv("NO_PROXY", upper)
		doc.SetEnv("no_proxy", lower)
	}

	// Keep the assistant's project/user instructions, data skills and auto-memory. Only the development workflows and
	// providers it does not use are hidden; bundled-skill and per-skill switches preserve explicitly enabled integrations.
	if !c.direct {
		doc.SetEnv("CLAUDE_CODE_DISABLE_BUNDLED_SKILLS", "1")
	}
	doc.DisablePlugins(disabledDevelopmentPlugins)
	if !c.direct {
		doc.SetSkillOverrides(disabledDevelopmentSkills)
	} else {
		doc.SetSkillOverrides(nil)
	}
	doc.UserSetup(cwd, c.profile) // a private profile: ~/.claude's instructions out, the user's skill switches in
	// Inbox AI-twin conversations never use shared auto-memory (CLAUDE_CODE_DISABLE_AUTO_MEMORY=1, no
	// autoMemoryDirectory) so untrusted external messages cannot pollute memory or trigger approval cards (#21454).
	if c.origin == d.InboxOrigin() || (!c.originKnown && d.Origin(id) == d.InboxOrigin()) || d.Visitor(id) || d.LocalMemoryOff(cwd) {
		doc.Delete("autoMemoryDirectory")
		doc.SetEnv("CLAUDE_CODE_DISABLE_AUTO_MEMORY", "1")
	} else if dir := d.ConversationMemoryDir(id, cwd); dir != "" {
		// One memory whichever profile the conversation runs in (memory_merge.go): Claude Code takes the directory from
		// --settings before the profile's own settings. A guest keeps none (guestSettingsFile turns auto memory off).
		doc.SetString("autoMemoryDirectory", dir)
	}

	b, err := doc.Marshal()
	if err != nil {
		return "", err
	}
	return d.Write(id, b)
}
