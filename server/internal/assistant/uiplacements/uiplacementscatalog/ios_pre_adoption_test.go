package uiplacementscatalog

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestIOSPreAdoptionKeepsShippedVisibility locks the host-pre-adoption pattern used by the
// #45619 Apple registry gap pass: iOS recommendations start hidden, while the released
// pre_adoption mount keeps the control's shipped position until the owner chooses a layout.
func TestIOSPreAdoptionKeepsShippedVisibility(t *testing.T) {
	const menuRegion assistantwire.UIPlacementRegionID = "core/navigation.sidebar-conversation-menu"
	const detailRegion assistantwire.UIPlacementRegionID = "core/tasks.detail-toolbar"
	const listRegion assistantwire.UIPlacementRegionID = "core/tasks.list-toolbar"
	const boardRegion assistantwire.UIPlacementRegionID = "core/tasks.board-toolbar"
	const headerActionsRegion assistantwire.UIPlacementRegionID = "core/conversation.header-actions"
	const headerOverflowRegion assistantwire.UIPlacementRegionID = "core/conversation.header-overflow"
	const chromeRegion assistantwire.UIPlacementRegionID = "core/conversation.chrome"
	const sidebarFooterRegion assistantwire.UIPlacementRegionID = "core/navigation.sidebar-footer"

	want := map[assistantwire.UIPlacementRegionID]map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility{
		menuRegion: {
			"core/navigation.conversation-mark-read": more,
			"core/navigation.conversation-rename":    more,
			"core/navigation.conversation-compact":   more,
			"core/navigation.conversation-clear":     more,
			"core/navigation.conversation-new-main":  more,
			"core/navigation.conversation-archive":   more,
			"core/navigation.conversation-delete":    more,
		},
		headerActionsRegion: {
			"core/conversation.screen": more,
		},
		headerOverflowRegion: {
			"core/conversation.panel-remove-task":   more,
			"core/conversation.botmux-display-mode": more,
		},
		chromeRegion: {
			"core/conversation.goal-bar": pinned,
		},
		sidebarFooterRegion: {
			"core/navigation.sidebar-new-space": pinned,
		},
		detailRegion: {
			"core/tasks.edit":       more,
			"core/tasks.rename":     more,
			"core/tasks.link-agent": more,
			"core/tasks.mark-seen":  more,
			"core/tasks.add-gate":   more,
		},
		listRegion: {
			"core/tasks.list-complete": more,
			"core/tasks.list-delete":   more,
			"core/tasks.list-open":     more,
		},
		boardRegion: {
			"core/tasks.create": pinned,
		},
	}

	cat := PublicCatalog()
	for regionID, entries := range want {
		region, ok := cat.Region(regionID)
		if !ok {
			t.Fatalf("region %s missing", regionID)
		}
		byID := map[assistantwire.UIPlacementID]EntryDef{}
		for _, entry := range region.Entries() {
			byID[entry.ID()] = entry
		}
		for id, shipped := range entries {
			entry, ok := byID[id]
			if !ok {
				t.Fatalf("%s missing from %s", id, regionID)
			}
			for _, scope := range []assistantwire.UIPlacementScope{"ios:compact", "ios:regular"} {
				se, supported := entry.Scope(scope)
				if !supported {
					t.Fatalf("%s not offered on %s", id, scope)
				}
				if se.Recommended().Visibility() != hidden {
					t.Fatalf("%s %s recommended = %q, want hidden", id, scope, se.Recommended().Visibility())
				}
				mount, ok := se.Released().Mount("pre_adoption")
				if !ok {
					t.Fatalf("%s %s has no pre_adoption mount", id, scope)
				}
				if mount.Visibility() != shipped {
					t.Fatalf("%s %s pre_adoption = %q, want %q", id, scope, mount.Visibility(), shipped)
				}
			}
		}
	}

	// Find in Chat / Context Details are offered on both iOS widths; the recommendation starts
	// hidden while the pre-adoption mount keeps the shipped More position (#48537 follow-up).
	header, ok := cat.Region("core/conversation.header")
	if !ok {
		t.Fatal("conversation header region missing")
	}
	headerByID := map[assistantwire.UIPlacementID]EntryDef{}
	for _, entry := range header.Entries() {
		headerByID[entry.ID()] = entry
	}
	for _, id := range []assistantwire.UIPlacementID{
		"core/conversation.find", "core/conversation.context-details",
	} {
		entry := headerByID[id]
		for _, scope := range []assistantwire.UIPlacementScope{"ios:compact", "ios:regular"} {
			se, supported := entry.Scope(scope)
			if !supported {
				t.Fatalf("%s missing %s", id, scope)
			}
			if se.Recommended().Visibility() != hidden {
				t.Fatalf("%s %s recommended = %q, want hidden", id, scope, se.Recommended().Visibility())
			}
			mount, ok := se.Released().Mount("pre_adoption")
			if !ok || mount.Visibility() != more {
				t.Fatalf("%s %s pre_adoption = %+v, want more", id, scope, mount)
			}
		}
	}

	// Shared ids (mark-seen, add-gate, create) keep each platform's recommendation and
	// pre-adoption mount independent: adding iOS must not move Harmony's pinned positions.
	for _, tc := range []struct {
		regionID assistantwire.UIPlacementRegionID
		id       assistantwire.UIPlacementID
		ios      assistantwire.UIPlacementVisibility
		harmony  assistantwire.UIPlacementVisibility
	}{
		{detailRegion, "core/tasks.mark-seen", more, pinned},
		{detailRegion, "core/tasks.add-gate", more, more},
		{boardRegion, "core/tasks.create", pinned, pinned},
	} {
		region, ok := cat.Region(tc.regionID)
		if !ok {
			t.Fatalf("region %s missing", tc.regionID)
		}
		var entry EntryDef
		found := false
		for _, candidate := range region.Entries() {
			if candidate.ID() == tc.id {
				entry, found = candidate, true
				break
			}
		}
		if !found {
			t.Fatalf("%s missing from %s", tc.id, tc.regionID)
		}
		for _, scope := range []assistantwire.UIPlacementScope{"harmony:compact", "harmony:regular"} {
			se, supported := entry.Scope(scope)
			if !supported {
				t.Fatalf("%s not offered on %s", tc.id, scope)
			}
			if se.Recommended().Visibility() != hidden {
				t.Fatalf("%s %s recommendation = %q, want hidden", tc.id, scope, se.Recommended().Visibility())
			}
			mount, ok := se.Released().Mount("pre_adoption")
			if !ok || mount.Visibility() != tc.harmony {
				t.Fatalf("%s %s pre_adoption = %+v, want %q", tc.id, scope, mount, tc.harmony)
			}
		}
	}

	// Web keeps its own add-gate mount; the iOS addition must not change it.
	addGate, ok := func() (EntryDef, bool) {
		region, ok := cat.Region(detailRegion)
		if !ok {
			return EntryDef{}, false
		}
		for _, entry := range region.Entries() {
			if entry.ID() == "core/tasks.add-gate" {
				return entry, true
			}
		}
		return EntryDef{}, false
	}()
	if !ok {
		t.Fatal("core/tasks.add-gate missing")
	}
	web, supported := addGate.Scope("web:regular")
	if !supported || web.Recommended().Visibility() != hidden {
		t.Fatalf("add-gate web recommendation changed: %+v", web)
	}
	webMount, ok := web.Released().Mount("pre_adoption")
	if !ok || webMount.Visibility() != more {
		t.Fatalf("add-gate web pre_adoption = %+v, want more", webMount)
	}

	// The removed Apple-specific ids must not survive in the catalog.
	for _, banned := range []assistantwire.UIPlacementID{"core/tasks.add-blocker", "core/tasks.new-task"} {
		for _, region := range cat.Regions() {
			for _, entry := range region.Entries() {
				if entry.ID() == banned {
					t.Fatalf("%s must be removed, still present in %s", banned, region.RegionID())
				}
			}
		}
	}

	// The Web declaration keeps its shipped recommendation for reused menu ids.
	menuRegionDef, _ := cat.Region(menuRegion)
	for _, entry := range menuRegionDef.Entries() {
		if !slices.Contains([]assistantwire.UIPlacementID{
			"core/navigation.conversation-mark-read", "core/navigation.conversation-delete",
		}, entry.ID()) {
			continue
		}
		se, ok := entry.Scope("web:regular")
		if !ok || se.Recommended().Visibility() != more {
			t.Fatalf("%s web:regular recommendation changed", entry.ID())
		}
	}
}
