package models

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// MigrationLauncher resolves the assistant launcher actually advertised by the target machine. An exact name is
// preferred; a different assistant-capable name is an explicit mapping. Partial or unknown inventory fails closed.
func (c *Component) MigrationLauncher(ctx context.Context, machine, preferred string) (
	name, state, mapping, reason string) {
	if c == nil {
		return "", "unknown", "unknown", "launcher_inventory_unavailable"
	}
	list, _, known, partial, err := c.machineLaunchersOn(ctx, machine, "")
	if err != nil || !known || partial {
		return "", "unknown", "unknown", "launcher_inventory_unknown"
	}
	preferred = strings.TrimSpace(preferred)
	return selectMigrationLauncher(list, preferred)
}

func selectMigrationLauncher(list []proto.Launcher, preferred string) (
	name, state, mapping, reason string) {
	if preferred != "" {
		for _, launcher := range list {
			if launcher.Name == preferred && launcher.Assistant {
				return launcher.Name, "available", "exact", ""
			}
		}
	}
	for _, launcher := range list {
		if launcher.Assistant {
			return launcher.Name, "available", "mapped", ""
		}
	}
	return "", "unavailable", "unknown", "launcher_not_advertised"
}
