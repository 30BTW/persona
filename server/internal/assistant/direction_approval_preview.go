package assistant

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) directionApprovalNames(ctx context.Context, cfg Settings, before, after []string) map[string]string {
	ids := append(slices.Clone(before), after...)
	names := s.leaderNames(ctx, ids)
	for id, name := range names {
		if name != id && slices.Contains(cfg.Leaders, id) {
			continue
		}
		session, machine, ok := s.leaderCandidateSession(ctx, cfg, id)
		if !ok {
			continue
		}
		space := runSpace(session)
		if s.justMeNow(machine, id) || session.HiddenByDirectory() || s.hiddenByDirectory(machine, session) ||
			space != "" && interactionTrackPolicyBlocked(s.trackPolicy(ctx, space)) {
			names[id] = id
		} else if name == id && session.Title != id {
			names[id] = clip(oneLine(session.Title), 40)
		}
	}
	disambiguateApprovalNames(names)
	return names
}

// Disambiguate repeated display names and use short IDs when a name is unavailable.
func disambiguateApprovalNames(names map[string]string) {
	counts := make(map[string]int, len(names))
	for id, name := range names {
		if name == "" || name == id {
			name = settings.ShortApprovalID(id)
			names[id] = name
		}
		counts[name]++
	}
	for id, name := range names {
		if counts[name] > 1 && name != settings.ShortApprovalID(id) {
			names[id] = name + " (" + settings.ShortApprovalID(id) + ")"
		}
	}
}

func (s *Service) machineApprovalNames(ctx context.Context, ids []string) map[string]string {
	names := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return names
	}
	for _, id := range ids {
		names[id] = id
	}
	for _, d := range s.devices(ctx) {
		if _, ok := names[d.ID]; ok && d.Name != "" {
			names[d.ID] = d.Name
		}
	}
	disambiguateApprovalNames(names)
	return names
}

func directionApprovalGroup(l i18n.Lang, before, after []string, names map[string]string) settings.CardDiffGroup {
	group := settings.CardDiffGroup{Title: i18n.T(l, "assistant-settings_tool.title_leaders")}
	var keptBefore, keptAfter []string
	seen := make(map[string]bool, len(before))
	for _, id := range before {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if slices.Contains(after, id) {
			keptBefore = append(keptBefore, id)
		} else {
			group.Fields = append(group.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "removed"), Before: names[id]})
			group.Note = settings.DiffLabel(l, "direction_removal_note")
		}
	}
	for index, id := range after {
		if slices.Contains(before, id) {
			keptAfter = append(keptAfter, id)
		} else {
			name := i18n.T(l, "assistant-settings_diff.direction_position", i18n.Args{"name": names[id], "position": strconv.Itoa(index + 1)})
			group.Fields = append(group.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "added"), Before: name})
		}
	}
	// Insertions and removals can shift indexes without changing the order of the remaining directions.
	if !slices.Equal(keptBefore, keptAfter) {
		start, end := 0, len(keptBefore)
		for keptBefore[start] == keptAfter[start] {
			start++
		}
		for keptBefore[end-1] == keptAfter[end-1] {
			end--
		}
		show := func(ids []string) string {
			labels := make([]string, 0, len(ids))
			for _, id := range ids {
				labels = append(labels, names[id])
			}
			return strings.Join(labels, " · ")
		}
		group.Fields = append(group.Fields, settings.DiffField(settings.DiffLabel(l, "direction_order"), show(keptBefore[start:end]), show(keptAfter[start:end])))
	}
	if len(group.Fields) == 0 {
		group.Note = settings.DiffLabel(l, "directions_order_unchanged")
	}
	return group
}
