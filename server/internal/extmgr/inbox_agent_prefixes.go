package extmgr

import (
	"cmp"
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/agentprefix"
)

// inboxAgentPrefixes returns the active trigger prefixes configured on enabled connector extensions
// that declare /agent trigger configuration (agent_prefix, agent_prefix_aliases, agent_prefix_routes,
// and agent_model_aliases when Agent prefix triggering is enabled).
//
// When no matching extension is installed/enabled or its Agent trigger is off, it returns (nil, false),
// preserving default "/agent" blocking. When extension state cannot be loaded or parsed, it returns
// (nil, true) so callers fail closed.
func (h *Manager) inboxAgentPrefixes() (prefixes []string, unreadable bool) {
	if h == nil {
		return nil, false
	}
	if h.extensions == nil || h.extensions.reg == nil {
		if _, hasStore := h.store.(extension.Store); hasStore {
			return nil, true
		}
		return nil, false
	}
	if h.extensions.loadFailed.Load() {
		return nil, true
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range h.extensions.reg.Snapshots() {
		if !p.Record.Enabled || p.Problem != "" || !agentprefix.IsExtension(p) {
			continue
		}
		var saved, effective json.RawMessage
		if c, ok := p.Legacy.(ExtensionConfig); ok {
			saved = c.Config
			if p.Schema != nil {
				effective = p.Schema.Effective(saved)
			} else {
				effective = saved
			}
		} else {
			saved = h.extensions.reg.SavedConfig(p)
			effective = h.extensions.reg.Config(p)
		}
		parsed, active, err := assistantwire.ParseAgentPrefixConfig(saved, effective)
		if err != nil {
			return nil, true
		}
		if !active {
			continue
		}
		for _, prefix := range parsed {
			key := strings.ToLower(prefix)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, prefix)
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := utf8.RuneCountInString(out[i]), utf8.RuneCountInString(out[j])
		if ri != rj {
			return ri > rj
		}
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return cmp.Compare(out[i], out[j]) < 0
	})
	return out, false
}
