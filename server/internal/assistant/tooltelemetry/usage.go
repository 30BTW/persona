package tooltelemetry

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func usageWindow(window, sceneName string, now time.Time) (assistantwire.CapabilityUsage, toolfold.Scene, error) {
	window, sceneName = cmp.Or(window, "7d"), cmp.Or(sceneName, "all")
	days := 7
	switch window {
	case "7d":
	case "30d":
		days = 30
	default:
		return assistantwire.CapabilityUsage{}, toolfold.Scene{}, i18n.Err("assistant-capabilities.invalid_window")
	}
	scene, err := capabilityLoadingScene(sceneName)
	if err != nil {
		return assistantwire.CapabilityUsage{}, scene, err
	}
	return assistantwire.CapabilityUsage{
		Window: window, StartDay: now.UTC().AddDate(0, 0, 1-days).Format(time.DateOnly), EndDay: now.UTC().Format(time.DateOnly),
		Scene: sceneName, LoadingScene: scene.Name(), RecommendedBudgetBytes: toolfold.SceneBudget(scene),
	}, scene, nil
}

func capabilityLoadingScene(name string) (toolfold.Scene, error) {
	if name == "" || name == "all" {
		return toolfold.SceneMain, nil
	}
	scene, _ := toolfold.ParseScene(name)
	if !entryScene(scene) {
		return scene, i18n.Err("assistant-capabilities.invalid_scene")
	}
	return scene, nil
}

func (c *Component) usageRows(ctx context.Context, window assistantwire.CapabilityUsage) (map[capabilityKey]dailyRow, error) {
	store := c.database()
	if store == nil {
		return nil, errDatabaseUnavailable
	}
	result := make(map[capabilityKey]dailyRow)
	err := store.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT kind, name, sum(calls_total)::bigint, sum(calls_direct)::bigint,
			sum(calls_folded)::bigint, sum(calls_error)::bigint, sum(total_duration_ms)::bigint, max(last_used_at)
			FROM capability_usage_daily WHERE manager_id = $1 AND day BETWEEN $2::text::date AND $3::text::date
			AND ($4 = 'all' OR scene = $4) GROUP BY kind, name`, c.managerID, window.StartDay, window.EndDay, window.Scene)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row dailyRow
			if err := rows.Scan(&row.Kind, &row.Name, &row.CallsTotal, &row.CallsDirect, &row.CallsFolded, &row.CallsError, &row.TotalDurationMS, &row.LastUsedAt); err != nil {
				return err
			}
			result[capabilityKey{row.Kind, row.Name}] = row
		}
		return rows.Err()
	})
	return result, err
}

func summarizeUsage(reply assistantwire.CapabilityUsage, scene toolfold.Scene, rows map[capabilityKey]dailyRow, catalog Catalog,
	p pins, declared func(string) toolfold.Sensitivity, now time.Time) assistantwire.CapabilityUsage {
	sizes := foldadapt.Sizes(catalog.tools)
	states, defaultStates, visibility := catalog.loadingReport(scene, p, declared, now)
	descriptions := make(map[string]string, len(catalog.tools))
	for _, tool := range catalog.tools {
		descriptions[tool.Name] = tool.Description
	}
	keys := make(map[capabilityKey]bool)
	var total dailyRow
	for key, row := range rows {
		keys[key] = true
		total.CallsTotal += row.CallsTotal
		total.CallsDirect += row.CallsDirect
		total.CallsFolded += row.CallsFolded
		total.CallsError += row.CallsError
		total.TotalDurationMS += row.TotalDurationMS
		if row.LastUsedAt.After(total.LastUsedAt) {
			total.LastUsedAt = row.LastUsedAt
		}
	}
	for name, size := range sizes {
		keys[capabilityKey{assistantwire.CapabilityTool, name}] = true
		if states[name] == assistantwire.CapabilityStateEager {
			reply.EagerContextBytes += size
		}
	}
	for key := range p {
		if reply.Scene == "all" || key.scene == "*" || key.scene == reply.Scene {
			keys[key.capabilityKey] = true
		}
	}
	reply.Totals = usageCounts(total)
	reply.Items = make([]assistantwire.CapabilityUsageEntry, 0, len(keys))
	for key := range keys {
		item := assistantwire.CapabilityUsageEntry{
			Name: key.name, Kind: key.kind, CapabilityUsageCounts: usageCounts(rows[key]),
			EffectiveState: assistantwire.CapabilityStateExcluded, PinOverride: p.mode(key, scene),
			DefaultState:   assistantwire.CapabilityStateExcluded,
			Recommendation: assistantwire.CapabilityRecommendNone,
		}
		switch key.kind {
		case assistantwire.CapabilityTool:
			item.SchemaBytes = sizes[key.name]
			item.Source = catalog.source(key.name, item.SchemaBytes > 0)
			item.Description = toolfold.CompactDescription(descriptions[key.name])
			if visibility.Mode != assistantwire.ToolVisibilityFailClosed {
				item.Visibility = assistantwire.CapabilityVisibilityDisabled
				if visibility.Allows(compat.MCPToolIdentity(key.name)) {
					item.Visibility = assistantwire.CapabilityVisibilityAllowed
				}
			}
			item.EffectiveState = cmp.Or(states[key.name], assistantwire.CapabilityStateExcluded)
			item.DefaultState = cmp.Or(defaultStates[key.name], assistantwire.CapabilityStateExcluded)
			item.SensitiveLocked = toolfold.SensitivityOf(key.name, declared) == toolfold.SensitivityHigh
			if catalog.folding && !catalog.loadAll {
				item.Recommendation = recommend(item, reply.RecommendedBudgetBytes-reply.EagerContextBytes, total.CallsTotal)
			}
		case assistantwire.CapabilityMCPServer:
			item.Source = "external_mcp"
		case assistantwire.CapabilitySkill:
			item.Source = "skill"
		case assistantwire.CapabilityCLITool:
			item.Source = "cli"
		}
		reply.Items = append(reply.Items, item)
	}
	slices.SortFunc(reply.Items, func(a, b assistantwire.CapabilityUsageEntry) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(b.CallsTotal, a.CallsTotal), cmp.Compare(a.Name, b.Name))
	})
	return reply
}

func (c Catalog) source(name string, available bool) string {
	switch {
	case c.extensions[name]:
		return "extension"
	case strings.HasPrefix(name, "phone_"):
		return "phone"
	case available || builtinNames()[name]:
		return "persona"
	default:
		return "unknown"
	}
}

func usageCounts(row dailyRow) assistantwire.CapabilityUsageCounts {
	c := assistantwire.CapabilityUsageCounts{
		CallsTotal: row.CallsTotal, CallsDirect: row.CallsDirect, CallsFolded: row.CallsFolded, CallsError: row.CallsError,
		LastUsedAt: row.LastUsedAt.UTC(),
	}
	if c.CallsTotal > 0 {
		c.FoldRate = float64(row.CallsFolded) / float64(row.CallsTotal)
		c.ErrorRate = float64(row.CallsError) / float64(row.CallsTotal)
		c.AvgDurationMS = float64(row.TotalDurationMS) / float64(row.CallsTotal)
	}
	return c
}

func recommend(item assistantwire.CapabilityUsageEntry, freeBytes int, windowCalls int64) assistantwire.CapabilityRecommendation {
	if item.SensitiveLocked || item.PinOverride != assistantwire.CapabilityPinDefault {
		return assistantwire.CapabilityRecommendNone
	}
	if item.EffectiveState == assistantwire.CapabilityStateFolded && item.CallsFolded >= 5 &&
		item.FoldRate >= 0.5 && item.ErrorRate <= 0.2 && item.SchemaBytes <= freeBytes {
		return assistantwire.CapabilityRecommendPin
	}
	if item.EffectiveState == assistantwire.CapabilityStateEager && item.CallsTotal == 0 && windowCalls >= 5 {
		return assistantwire.CapabilityRecommendFold
	}
	return assistantwire.CapabilityRecommendNone
}
