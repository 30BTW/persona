package dispatchcontrol

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/devices"
)

// ResolveWaitMachine keeps existing watch name, alias and device UID resolution.
func ResolveWaitMachine(caller, requested string, canonical func(string) string, known func(string) bool, devs interface{ List() []devices.Summary }, physical any) (string, error) {
	if canonical == nil {
		canonical = func(s string) string { return s }
	}
	if known == nil {
		known = func(string) bool { return false }
	}
	caller = strings.TrimSpace(caller)
	requested = strings.TrimSpace(requested)
	if requested == "" {
		requested = caller
	}
	requested = canonical(requested)
	if requested != "" {
		if known(requested) {
			return requested, nil
		}
	}
	if devs == nil {
		if requested != "" && requested == canonical(caller) {
			return requested, nil
		}
		return "", fmt.Errorf("unknown watch computer %q; omit machine to use the calling Agent's computer", requested)
	}
	available := make([]string, 0)
	var nameMatches []string
	for _, m := range devs.List() {
		if m.ID != "" {
			available = append(available, m.ID)
		}
		if m.Name != "" {
			if m.ID != "" && m.Name == requested {
				nameMatches = append(nameMatches, m.ID)
			}
			if m.ID != "" {
				available = append(available, m.Name)
			}
		}
	}
	if len(nameMatches) > 0 {
		sort.Strings(nameMatches)
		nameMatches = slices.Compact(nameMatches)
		if len(nameMatches) == 1 {
			return nameMatches[0], nil
		}
		return "", fmt.Errorf("ambiguous watch computer %q; matches multiple computers: %s (use the computer id)", requested, strings.Join(nameMatches, ", "))
	}
	if views, ok := physical.(interface{ Views() []devices.View }); ok {
		var uidMatches []string
		for _, v := range views.Views() {
			if v.ID != "" && v.Info.MachineUID != "" && v.Info.MachineUID == requested {
				uidMatches = append(uidMatches, v.ID)
			}
		}
		if len(uidMatches) > 0 {
			sort.Strings(uidMatches)
			uidMatches = slices.Compact(uidMatches)
			if len(uidMatches) == 1 {
				return uidMatches[0], nil
			}
			return "", fmt.Errorf("ambiguous watch computer %q; matches multiple computers: %s (use the computer id)", requested, strings.Join(uidMatches, ", "))
		}
	}
	sort.Strings(available)
	available = slices.Compact(available)
	if len(available) == 0 {
		return "", fmt.Errorf("unknown watch computer %q; no registered computers are available (omit machine to use the calling Agent's computer)", requested)
	}
	return "", fmt.Errorf("unknown watch computer %q; use a registered computer id or name: %s (or omit machine for the calling Agent's computer)", requested, strings.Join(available, ", "))
}
