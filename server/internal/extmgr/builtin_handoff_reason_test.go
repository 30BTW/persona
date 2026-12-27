package extmgr

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// handoffShown is id's market_handoff as the owner's two existing reads answer it: the extension's own page
// (personad extension show; "" when it is not listed) and the upgrades list (personad extension upgrades).
func handoffShown(t *testing.T, h *Manager, phone, id string) (page, list string) {
	t.Helper()
	mux := h.routes()
	if code, out := call(t, mux, "GET", "/api/v1/extensions/"+id+"/-/", phone, ""); code == 200 {
		page, _ = out["market_handoff"].(string)
	}
	code, out := call(t, mux, "GET", "/api/v1/extensions/-/upgrades", phone, "")
	if code != 200 {
		t.Fatalf("upgrades: %d %v", code, out)
	}
	handoffs, _ := out["market_handoffs"].(map[string]any)
	list, _ = handoffs[id].(string)
	return page, list
}

// Each installation state of a built-in has a definite answer on the reads the owner already has.
func TestMarketHandoffStates(t *testing.T) {
	t.Run("saved, on and granted: goes in by itself", func(t *testing.T) {
		h, phone, reg, _ := autoHandoffHub(t, true)
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		if page, list := handoffShown(t, h, phone, standardID); page != upgradeAvailable || list != upgradeAvailable {
			t.Fatalf("before = %q, %q", page, list)
		}
		h.extensionUpgrades().upgrade(t.Context())
		if got := reg.SnapshotExact(standardID).Record.Source; got != extension.SourceInstalled {
			t.Fatalf("source = %q, want the market package", got)
		}
		if page, list := handoffShown(t, h, phone, standardID); page != "" || list != "" {
			t.Fatalf("a market extension still has a handoff: %q, %q", page, list)
		}
		waitLong(t, "the upgrade to settle", func() bool {
			s, err := h.extensionUpgrades().settingsForTest(t.Context())
			return err == nil && s.Last[standardID].Kind == "upgraded"
		})
	})
	t.Run("saved, on and granted, but the market has no such package", func(t *testing.T) {
		h, phone, _, _ := autoHandoffHub(t, true)
		if page, list := handoffShown(t, h, phone, standardID); page != autohandoff.NotOffered || list != autohandoff.NotOffered {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("the market package asks for more", func(t *testing.T) {
		h, phone, reg, _ := autoHandoffHub(t, true)
		publishFixtureMarket(t, h, phone, moreNetworkDir(t))
		h.extensionUpgrades().upgrade(t.Context())
		if got := reg.SnapshotExact(standardID).Record.Source; got != extension.SourceBuiltin {
			t.Fatalf("source = %q: more permissions went in unasked", got)
		}
		if page, list := handoffShown(t, h, phone, standardID); page != upgradeNeedsConsent || list != upgradeNeedsConsent {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("switched off", func(t *testing.T) {
		h, phone, reg, _ := autoHandoffHub(t, true)
		if err := reg.SetEnabled(t.Context(), standardID, false, "test"); err != nil {
			t.Fatal(err)
		}
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		if page, list := handoffShown(t, h, phone, standardID); page != autohandoff.Disabled || list != autohandoff.Disabled {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("on by default and never saved: goes in by itself", func(t *testing.T) {
		h, phone, store := unsavedBuiltinHub(t, true)
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		if page, list := handoffShown(t, h, phone, standardID); page != upgradeAvailable || list != upgradeAvailable {
			t.Fatalf("handoff = %q, %q", page, list)
		}
		requireNoRow(t, store) // saved only when the package goes in
	})
	t.Run("never saved, with settings an uninstall left", func(t *testing.T) {
		h, phone, store := unsavedBuiltinHub(t, true, true)
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		h.extensionUpgrades().upgrade(t.Context())
		if page, list := handoffShown(t, h, phone, standardID); page != autohandoff.NotSaved || list != autohandoff.NotSaved {
			t.Fatalf("handoff = %q, %q", page, list)
		}
		requireNoRow(t, store)
	})
	t.Run("off by default and never saved", func(t *testing.T) {
		h, phone, store := unsavedBuiltinHub(t, false)
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		if p := h.extensions.reg.SnapshotExact(standardID); p.Record.Enabled || !p.Record.MemoryOnlyBuiltin() {
			t.Fatalf("not a switched-off, never saved built-in: %+v", p.Record)
		}
		if page, list := handoffShown(t, h, phone, standardID); page != autohandoff.Disabled || list != autohandoff.Disabled {
			t.Fatalf("handoff = %q, %q", page, list)
		}
		if review := reviewShown(t, h, phone, ""); len(review.HandoffReview) != 0 {
			t.Fatalf("a switched-off built-in is offered: %+v", review.HandoffReview)
		}
		requireNoRow(t, store)
	})
	t.Run("module switched off", func(t *testing.T) {
		const id = "weekly-review"
		if _, ok := builtinext.LookupProgram(id); !ok {
			t.Skip("the weekly-review module is not in this build")
		}
		h := newTestManager(t)
		h.SyncModules(moduleswitch.Off(id))
		h.store = &marketTestStore{extensionStore: newExtensionStore()}
		startTestExtensions(t, h)
		if page, list := handoffShown(t, h, deviceToken("dev_phone", roleFull), id); page != "" || list != autohandoff.ModuleOff {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("module switched off while running", func(t *testing.T) {
		h, phone, reg, _ := autoHandoffHub(t, true)
		reg.HoldModule(standardID, true)
		if _, list := handoffShown(t, h, phone, standardID); list != autohandoff.ModuleOff {
			t.Fatalf("handoff = %q", list)
		}
		reg.HoldModule(standardID, false)
		if page, list := handoffShown(t, h, phone, standardID); page != autohandoff.NotOffered || list != autohandoff.NotOffered {
			t.Fatalf("switched on again: %q, %q", page, list)
		}
	})
	t.Run("voice written in hub.json", func(t *testing.T) {
		h := voiceHub(t, newExtensionStore(), voiceEntry("talk"))
		phone := deviceToken("dev_phone", roleFull)
		if page, list := handoffShown(t, h, phone, "talk"); page != autohandoff.HubJSON || list != autohandoff.HubJSON {
			t.Fatalf("handoff = %q, %q", page, list)
		}
	})
	t.Run("voice from its form, and a built-in with no package", func(t *testing.T) {
		h := voiceHub(t, newExtensionStore())
		phone := deviceToken("dev_phone", roleFull)
		if page, list := handoffShown(t, h, phone, voiceExtensionID); page != autohandoff.Manual || list != autohandoff.Manual {
			t.Fatalf("voice = %q, %q", page, list)
		}
		if page, list := handoffShown(t, h, phone, "cua"); page != autohandoff.BuiltinOnly || list != autohandoff.BuiltinOnly {
			t.Fatalf("cua = %q, %q", page, list)
		}
	})
}

// A build that adds a permission to a built-in under the same version keeps the program running on what the owner
// approved, leaves its row alone and holds the handoff. It used to say nothing about it: second-opinion and
// weekly-review stayed built in after their manifests gained models.catalog.read (#37341). Approving the permission
// releases the handoff to a package with the same capabilities.
func TestMarketHandoffWaitsForAPermissionTheBuiltinGained(t *testing.T) {
	const gained = "models.catalog.read"
	for _, id := range []string{"second-opinion", "weekly-review"} {
		t.Run(id, func(t *testing.T) {
			ctx := t.Context()
			h, current, market, rec := realAutoHandoffHub(t, id, true)
			store := h.store.(*marketTestStore)
			raw, err := os.ReadFile(filepath.Join("../../extensions", id, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			var older map[string]any
			if err := json.Unmarshal(raw, &older); err != nil {
				t.Fatal(err)
			}
			permissions := older["permissions"].(map[string]any)
			hub := slices.DeleteFunc(slices.Clone(permissions["hub"].([]any)), func(scope any) bool { return scope == gained })
			if len(hub) == len(permissions["hub"].([]any)) {
				t.Fatalf("the manifest no longer asks for %s", gained)
			}
			permissions["hub"] = hub
			olderRaw, err := json.Marshal(older)
			if err != nil {
				t.Fatal(err)
			}
			start := func(manifest []byte) *extension.Registry {
				return restartWithBuiltin(t, h, id, builtinext.StandardExtension{Module: id, Subcommand: id, Manifest: manifest, AutoHandoff: true})
			}
			store.mu.Lock()
			delete(store.rows, id)
			store.mu.Unlock()
			reg := start(olderRaw)
			if err := reg.SetEnabled(ctx, id, true, "test"); err != nil {
				t.Fatal(err)
			}
			saved := reg.SnapshotExact(id).Record

			reg = start(raw)
			p := reg.SnapshotExact(id)
			if p.PendingBuiltin == nil || !p.Record.Enabled || p.Problem != "" || !p.Record.UpdatedAt.Equal(saved.UpdatedAt) ||
				p.Record.Version != current.Record.Version {
				t.Fatalf("not running on the older grant: pending=%v record=%+v problem=%q", p.PendingBuiltin != nil, p.Record, p.Problem)
			}
			d := h.extensions.detail(ctx, p)
			if d.Market != "" || d.AutoUpgrade != nil || d.Upgrade != nil || d.UpgradeNote != nil {
				t.Fatalf("not the reported symptom: %+v", d.ExtensionView)
			}
			if d.MarketHandoff != upgradeNeedsConsent || len(d.PendingPermissions) != 1 || d.PendingDigest == "" {
				t.Fatalf("handoff %q, pending %+v (%q)", d.MarketHandoff, d.PendingPermissions, d.PendingDigest)
			}

			if !h.builtinMarketUpgrade(rec, &extension.MarketEntry{Parsed: market}) {
				t.Fatal("the owner cannot confirm its package while the permission waits")
			}
			if err := reg.ApproveBuiltinUpgrade(ctx, id, d.PendingDigest, "test"); err != nil {
				t.Fatal(err)
			}
			p = reg.SnapshotExact(id)
			if id == "weekly-review" {
				// Approving the built-in scope does not grant the market's new tools.
				if len(market.MCPTools()) == 0 || !extension.AutoUpgradeNeedsConsent(p, market) {
					t.Fatal("the published weekly review tools still need consent")
				}
				// Isolate the original scope change with an otherwise identical package.
				withoutTools := *market
				withoutTools.Contributes = maps.Clone(market.Contributes)
				delete(withoutTools.Contributes, mcpToolsPoint)
				market = &withoutTools
			}
			if !h.autoHandoffEligible(p) || !h.builtinAutoMarketUpgrade(rec, &extension.MarketEntry{Parsed: market}) ||
				extension.AutoUpgradeNeedsConsent(p, market) {
				t.Fatalf("once approved, the market package still waits: %+v", p.Record)
			}
		})
	}
}

// The command names every reason in words, once: a built-in with a newer version is in the list above already.
func TestPrintHandoffs(t *testing.T) {
	handoffs := map[string]string{"github": upgradeNeedsConsent}
	for _, reason := range []string{upgradeNeedsConsent, upgradeIncompatible, autohandoff.Disabled, autohandoff.NotSaved, autohandoff.ModuleOff,
		autohandoff.HubJSON, autohandoff.Manual, autohandoff.BuiltinOnly, autohandoff.NotOffered, autohandoff.Blocked} {
		handoffs["x-"+strings.ReplaceAll(reason, "_", "-")] = reason
	}
	for _, l := range i18n.Langs {
		var b bytes.Buffer
		printUpgrades(l, &b, upgradesView{Auto: true, MarketHandoffs: handoffs,
			Upgrades: []ExtensionUpgrade{{ID: "github", Market: "official", From: "1.0.0", To: "1.0.0", State: upgradeNeedsConsent}}})
		out := b.String()
		if strings.Count(out, "github") != 2 || !strings.Contains(out, "personad extension upgrade x-needs-permission --approve-builtin") { // its line and the command in it
			t.Fatalf("%s:\n%s", l, out)
		}
		seen := map[string]bool{}
		for id := range handoffs {
			if id == "github" {
				continue
			}
			_, rest, ok := strings.Cut(out, "  "+id+" ")
			text, _, _ := strings.Cut(rest, "\n")
			if text = strings.TrimSpace(text); !ok || text == "" || strings.Contains(text, "extmgr-cli.") || seen[text] {
				t.Errorf("%s: %s reads %q", l, id, text)
			}
			seen[text] = true
		}
	}
}
