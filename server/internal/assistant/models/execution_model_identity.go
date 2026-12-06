package models

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

const execContextMarker = "[1m]"

type execModelScope struct{ machine, launcher string }

// claudePickAlias covers the tier aliases that select a single model. Default and opusplan keep their own semantics.
func claudePickAlias(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	switch strings.TrimSuffix(id, execContextMarker) {
	case "opus", "sonnet", "haiku", "fable":
		return id
	}
	return ""
}

// execModelAliases holds target IDs from a single launcher scope. An empty stored target denotes conflicting evidence.
type execModelAliases map[string]string

func (a execModelAliases) add(alias, target string) {
	alias, target = claudePickAlias(alias), strings.TrimSpace(target)
	if _, dynamic := apiTierAliasKey(target); alias == "" || target == "" || dynamic || strings.EqualFold(target, "default") {
		return
	}
	if prev, ok := a[alias]; ok && prev != target {
		target = ""
	}
	a[alias] = target
}

func (a execModelAliases) addRows(rows []proto.AgentModel, withoutMarker bool) {
	for _, row := range rows {
		if row.Custom || strings.EqualFold(row.ID, "default") || strings.EqualFold(strings.TrimSuffix(row.ID, execContextMarker), "opusplan") {
			continue
		}
		target := cmp.Or(row.Resolved, row.ID)
		a.add(row.ID, aliasContextModel(row.ID, target, withoutMarker))
		for _, alias := range row.Aliases {
			a.add(alias, aliasContextModel(alias, target, withoutMarker))
		}
	}
}

func aliasContextModel(alias, model string, withoutMarker bool) string {
	if model != "" && !withoutMarker && strings.HasSuffix(alias, execContextMarker) && !strings.HasSuffix(model, execContextMarker) {
		return model + execContextMarker
	}
	return model
}

// modelAlias uses the target launcher's configuration and this computer's menu only. The menu can supply an explicit
// context variant of its own. A conflict in either source, or disagreement between the two, cannot select a model.
func (d ExecDecl) modelAlias(machine, launcher, id string) (target string, conflict bool) {
	alias := claudePickAlias(id)
	if alias == "" {
		return "", false
	}
	configured := d.modelAliases[execModelScope{launcher: launcher}]
	discovered := d.modelAliases[execModelScope{machine: machine, launcher: launcher}]
	from := func(a execModelAliases) (string, bool) {
		if m, ok := a[alias]; ok {
			return m, true
		}
		if base, marked := strings.CutSuffix(alias, execContextMarker); marked {
			m, ok := a[base]
			return aliasContextModel(alias, m, d.noAliasContextMarker[launcher]), ok
		}
		return "", false
	}
	c, hasConfig := from(configured)
	m, hasMenu := from(discovered)
	if hasConfig && c == "" || hasMenu && m == "" || hasConfig && hasMenu && c != m {
		return "", true
	}
	return cmp.Or(c, m), false
}
