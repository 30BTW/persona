package extmgr

// Property tests for extension lifecycle rules: install/module gating,
// upgrade/rollback settings and version guards, package swap identity and
// drain receipts, and uninstall guards. Pure and deterministic: injected clock,
// in-memory stores, no goroutines, sleeps, database or network.

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
	"pgregory.net/rapid"
)

// The market handoff/version guard is monotonic: after cutover only a strictly
// newer parseable version is accepted, so a sequence of accepted upgrades
// strictly increases the installed version and a downgrade or equal version is
// refused. The first handoff accepts any non-empty version.
func TestRapidHandoffVersionGateMonotonic(t *testing.T) {
	versionGen := func(rt *rapid.T, tag string) string {
		return fmt.Sprintf("%d.%d.%d",
			rapid.IntRange(0, 5).Draw(rt, tag+"_major"),
			rapid.IntRange(0, 5).Draw(rt, tag+"_minor"),
			rapid.IntRange(0, 5).Draw(rt, tag+"_patch"))
	}
	rapid.Check(t, func(rt *rapid.T) {
		a, b, c := versionGen(rt, "a"), versionGen(rt, "b"), versionGen(rt, "c")
		pa, errA := extension.ParseVersion(a)
		pb, errB := extension.ParseVersion(b)
		pc, errC := extension.ParseVersion(c)
		if errA != nil || errB != nil || errC != nil {
			rt.Fatalf("ParseVersion failed: %v %v %v", errA, errB, errC)
		}
		// Post-cutover acceptance is exactly strictly-newer SemVer.
		if got, want := extension.HandoffVersionAccepted(false, b, a), pb.Compare(pa) > 0; got != want {
			rt.Fatalf("post-cutover acceptance for %s -> %s = %v, want %v", a, b, got, want)
		}
		if extension.HandoffVersionAccepted(false, a, a) {
			rt.Fatalf("equal version %s accepted as an upgrade", a)
		}
		if extension.HandoffVersionAccepted(false, b, a) && extension.HandoffVersionAccepted(false, a, b) {
			rt.Fatalf("both %s -> %s and %s -> %s accepted", a, b, b, a)
		}
		if pb.Compare(pa) > 0 && extension.HandoffVersionAccepted(false, a, b) {
			rt.Fatalf("downgrade %s -> %s accepted", b, a)
		}
		// Ordering is transitive.
		if pb.Compare(pa) > 0 && pc.Compare(pb) > 0 && !(pc.Compare(pa) > 0) {
			rt.Fatalf("version ordering not transitive: %s < %s < %s", a, b, c)
		}
		// First handoff accepts every non-empty market version.
		for _, market := range []string{"", a, b, "not-a-version"} {
			if got, want := extension.HandoffVersionAccepted(true, market, b), market != ""; got != want {
				rt.Fatalf("first handoff acceptance(%q) = %v, want %v", market, got, want)
			}
		}
		// A sequence of accepted post-cutover upgrades strictly increases.
		installed := "0.0.0"
		prev, _ := extension.ParseVersion(installed)
		for step := range rapid.IntRange(0, 6).Draw(rt, "steps") {
			candidate := versionGen(rt, fmt.Sprintf("cand_%d", step))
			parsed, err := extension.ParseVersion(candidate)
			if err != nil {
				rt.Fatalf("ParseVersion(%q): %v", candidate, err)
			}
			if extension.HandoffVersionAccepted(false, candidate, installed) {
				if parsed.Compare(prev) <= 0 {
					rt.Fatalf("accepted non-increasing upgrade %s -> %s", installed, candidate)
				}
				installed, prev = candidate, parsed
			} else if parsed.Compare(prev) > 0 {
				rt.Fatalf("refused newer version %s over %s", candidate, installed)
			}
		}
	})
}

// Upgrade settings and rollback transitions: blocked slots stay failed until a
// confirmed upgrade clears them, rolled-back/uncertain/superseded verdicts are
// exclusive, auto-off is the global or per-plugin switch, and clones do not
// share maps or slices.
func TestRapidUpgradeSettingsRollbackPrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		plugins := []string{"ext-a", "ext-b", "ext-c"}
		off := make([]string, 0, len(plugins))
		for _, id := range plugins {
			if rapid.Bool().Draw(rt, "off_"+id) {
				off = append(off, id)
			}
		}
		var auto *bool
		autoVal := rapid.Bool().Draw(rt, "auto")
		if rapid.Bool().Draw(rt, "explicit_auto") {
			auto = &autoVal
		}
		orig := extensionUpgradeSettings{
			Auto: auto, Off: off,
			Skipped:   map[string]string{"ext-a": "1.0.0"},
			Notified:  map[string]string{"ext-b": "2.0.0"},
			SkippedBy: map[string]string{"ext-a": skippedByUser},
			Blocked:   map[string]string{"ext-c": blockedRollbackFailed},
			Last:      map[string]ExtensionUpgradeNote{"ext-a": {Kind: "rolled_back", From: "0.9.0", To: "1.0.0"}},
		}
		for _, id := range plugins {
			want := (auto != nil && !*auto) || slices.Contains(off, id)
			if got := orig.autoOff(id); got != want {
				rt.Fatalf("autoOff(%q) = %v, want %v (auto=%v off=%v)", id, got, want, auto, off)
			}
		}
		cloned := orig.clone()
		if !slices.Equal(cloned.Off, orig.Off) || cloned.Auto != orig.Auto {
			rt.Fatal("clone did not preserve switches")
		}
		cloned.Off = append(cloned.Off, "ext-cloned")
		if len(cloned.Off) != len(off)+1 || len(orig.Off) != len(off) {
			rt.Fatal("clone shares the Off slice")
		}
		cloned.Skipped["ext-a"] = "changed"
		cloned.Notified["ext-b"] = "changed"
		cloned.SkippedBy["ext-a"] = "changed"
		cloned.Blocked["ext-c"] = "changed"
		cloned.Last["ext-a"] = ExtensionUpgradeNote{Kind: "changed"}
		if orig.Skipped["ext-a"] != "1.0.0" || orig.Notified["ext-b"] != "2.0.0" ||
			orig.SkippedBy["ext-a"] != skippedByUser || orig.Blocked["ext-c"] != blockedRollbackFailed ||
			orig.Last["ext-a"].Kind != "rolled_back" {
			rt.Fatalf("clone mutation leaked into original: %+v", orig)
		}
		cloned.Skipped["ext-new"] = "3.0.0"
		if _, leaked := orig.Skipped["ext-new"]; leaked {
			rt.Fatal("clone and original share a map")
		}

		// Apply rollback verdicts as a small state machine: at most one durable
		// effect per verdict; a block persists until watchConfirmed clears it.
		verdicts := []int{watchConfirmed, watchRolledBack, watchUncertain, watchRollbackFailed, watchRestoreFailed, watchSuperseded}
		blocked, skipped, failed := false, false, false
		for step := range rapid.IntRange(1, 12).Draw(rt, "steps") {
			v := rapid.SampledFrom(verdicts).Draw(rt, "verdict")
			tr := autohandoff.RollbackTransition(v)
			effects := 0
			if tr.SkipVersion != "" {
				effects++
			}
			if tr.BlockReason != "" {
				effects++
				if tr.BlockReason != blockedRollbackFailed && tr.BlockReason != blockedRestoreFailed {
					rt.Fatalf("step %d: unknown block reason %q", step, tr.BlockReason)
				}
			}
			if tr.MarkFailed {
				effects++
			}
			if tr.ClearBlock {
				effects++
			}
			if effects > 1 {
				rt.Fatalf("step %d: verdict %d produced combined effects %+v", step, v, tr)
			}
			switch v {
			case watchSuperseded:
				if tr != (autohandoff.RollbackEffect{}) {
					rt.Fatalf("step %d: superseded verdict recorded %+v", step, tr)
				}
			case watchConfirmed:
				if !tr.ClearBlock || tr.BlockReason != "" || tr.SkipVersion != "" || tr.MarkFailed {
					rt.Fatalf("step %d: confirmed verdict = %+v", step, tr)
				}
			case watchRolledBack:
				if tr.SkipVersion == "" || tr.BlockReason != "" || tr.MarkFailed || tr.ClearBlock {
					rt.Fatalf("step %d: clean rollback = %+v", step, tr)
				}
			case watchUncertain:
				if !tr.MarkFailed || tr.BlockReason != "" || tr.SkipVersion != "" || tr.ClearBlock {
					rt.Fatalf("step %d: uncertain verdict = %+v", step, tr)
				}
			case watchRollbackFailed:
				if tr.BlockReason != blockedRollbackFailed || tr.SkipVersion != "" || tr.MarkFailed || tr.ClearBlock {
					rt.Fatalf("step %d: rollback commit failure = %+v", step, tr)
				}
			case watchRestoreFailed:
				if tr.BlockReason != blockedRestoreFailed || tr.SkipVersion != "" || tr.MarkFailed || tr.ClearBlock {
					rt.Fatalf("step %d: restore failure = %+v", step, tr)
				}
			}
			if tr.SkipVersion != "" {
				skipped = true
			}
			if tr.BlockReason != "" {
				blocked = true
			}
			if tr.ClearBlock {
				blocked = false
			}
			if tr.MarkFailed {
				failed = true
			}

			// Real production checks on the transition outputs: a blocking
			// failure blocks the slot above every lower-priority signal, a clear
			// block leaves an otherwise clear slot available, and a clean rollback
			// skips the withdrawn version.
			switch {
			case tr.BlockReason != "":
				if got := autohandoff.CandidateState(autohandoff.CandidateFacts{
					Blocked: true, SkippedVersion: true, Disabled: true, Rename: true, AutoOff: true,
					NeedsConsent: true, BundleConsent: true, Failed: true, Busy: true,
				}); got != upgradeFailed {
					rt.Fatalf("step %d: blocking failure %q did not block the slot: %q", step, tr.BlockReason, got)
				}
			case tr.ClearBlock:
				if got := autohandoff.CandidateState(autohandoff.CandidateFacts{}); got != upgradeAvailable {
					rt.Fatalf("step %d: confirmed upgrade left a clear slot %q, want available", step, got)
				}
			case tr.SkipVersion != "":
				if got := autohandoff.CandidateState(autohandoff.CandidateFacts{SkippedVersion: true, Disabled: true, Failed: true, Busy: true}); got != upgradeSkipped {
					rt.Fatalf("step %d: rolled-back version %q did not skip the slot: %q", step, tr.SkipVersion, got)
				}
			}

			// Candidate precedence: bias the generator toward the high-priority
			// tail states (available, failed, waiting_idle) while still checking
			// the persisted block/skip state and the earlier precedence arms.
			var facts autohandoff.CandidateFacts
			switch rapid.SampledFrom([]string{
				"available", "available", "available",
				"failed", "failed", "failed",
				"busy", "busy", "busy",
				"persisted", "persisted",
				"incompatible", "disabled", "skipped", "rename", "consent", "auto_off", "blocked",
			}).Draw(rt, "candidate_kind") {
			case "available":
				facts = autohandoff.CandidateFacts{}
			case "failed":
				facts = autohandoff.CandidateFacts{Failed: true, Busy: rapid.Bool().Draw(rt, "failed_busy")}
			case "busy":
				facts = autohandoff.CandidateFacts{Busy: true}
			case "persisted":
				facts = autohandoff.CandidateFacts{
					NoPackage:      rapid.Bool().Draw(rt, "no_package"),
					Incompatible:   rapid.Bool().Draw(rt, "incompatible"),
					Blocked:        blocked,
					SkippedVersion: skipped,
					Disabled:       rapid.Bool().Draw(rt, "disabled"),
					Rename:         rapid.Bool().Draw(rt, "rename"),
					AutoOff:        rapid.Bool().Draw(rt, "candidate_auto_off"),
					NeedsConsent:   rapid.Bool().Draw(rt, "needs_consent"),
					BundleConsent:  rapid.Bool().Draw(rt, "bundle_consent"),
					Failed:         failed,
					Busy:           rapid.Bool().Draw(rt, "busy"),
				}
			case "incompatible":
				facts = autohandoff.CandidateFacts{NoPackage: rapid.Bool().Draw(rt, "no_package"), Incompatible: true, Blocked: blocked, SkippedVersion: skipped, Failed: true, Busy: true}
				if rapid.Bool().Draw(rt, "incompatible_swap") {
					facts.NoPackage, facts.Incompatible = true, rapid.Bool().Draw(rt, "incompatible_also")
				}
			case "disabled":
				facts = autohandoff.CandidateFacts{Disabled: true, Rename: rapid.Bool().Draw(rt, "rename"), NeedsConsent: true, AutoOff: true, Failed: true, Busy: true}
			case "skipped":
				facts = autohandoff.CandidateFacts{SkippedVersion: true, Disabled: true, Rename: true, AutoOff: true, NeedsConsent: true, BundleConsent: true, Failed: true, Busy: true}
			case "rename":
				facts = autohandoff.CandidateFacts{Rename: true, AutoOff: rapid.Bool().Draw(rt, "rename_auto_off"), Failed: true, Busy: true}
			case "consent":
				facts = autohandoff.CandidateFacts{NeedsConsent: true, BundleConsent: rapid.Bool().Draw(rt, "bundle"), Failed: true, Busy: true}
				if rapid.Bool().Draw(rt, "bundle_only") {
					facts.NeedsConsent, facts.BundleConsent = false, true
				}
			case "auto_off":
				facts = autohandoff.CandidateFacts{AutoOff: true, Failed: true, Busy: true}
			case "blocked":
				facts = autohandoff.CandidateFacts{Blocked: true, SkippedVersion: skipped, Disabled: true, Rename: true, AutoOff: true, NeedsConsent: true, BundleConsent: true, Failed: failed, Busy: true}
			}
			got := autohandoff.CandidateState(facts)
			valid := map[string]bool{
				upgradeAvailable: true, upgradeWaitingIdle: true, upgradeNeedsConsent: true,
				upgradeOff: true, upgradeSkipped: true, upgradeFailed: true, upgradeIncompatible: true,
			}
			if !valid[got] {
				rt.Fatalf("step %d: CandidateState returned unknown state %q", step, got)
			}
			want := upgradeAvailable
			switch {
			case facts.NoPackage || facts.Incompatible:
				want = upgradeIncompatible
			case facts.Blocked:
				want = upgradeFailed
			case facts.SkippedVersion:
				want = upgradeSkipped
			case facts.Disabled:
				want = upgradeOff
			case facts.Rename && facts.AutoOff:
				want = upgradeOff
			case facts.Rename:
				want = upgradeNeedsConsent
			case facts.NeedsConsent || facts.BundleConsent:
				want = upgradeNeedsConsent
			case facts.AutoOff:
				want = upgradeOff
			case facts.Failed:
				want = upgradeFailed
			case facts.Busy:
				want = upgradeWaitingIdle
			}
			if got != want {
				rt.Fatalf("step %d: autohandoff.CandidateState(%+v) = %q, want %q", step, facts, got, want)
			}
			// A disabled candidate outranks every lower-priority signal.
			negative := facts
			negative.NoPackage, negative.Incompatible = false, false
			negative.Blocked, negative.SkippedVersion = false, false
			negative.Disabled = true
			if got := autohandoff.CandidateState(negative); got != upgradeOff {
				rt.Fatalf("step %d: disabled candidate = %q, want off", step, got)
			}
		}
	})
}

// Package swap identity, drain receipts, module switches and uninstall guards
// fail closed: settings edits keep the package identity, package replacements
// change it, an incomplete or committing drain receipt never permits cutover.
func TestRapidPackageSwapIdentityAndGuards(t *testing.T) {
	baseTime := time.Unix(1_700_000_000, 0).UTC()
	base := func() *extension.Extension {
		return &extension.Extension{
			Record: extension.Record{
				ID: "ext-1", StorageID: "ext-1-storage", Version: "1.2.3", PreviousVersion: "1.2.2",
				Source: extension.SourceInstalled, Origin: "market-a", PackageDigest: "sha256:abc",
				InstalledAt: baseTime, Enabled: true, Config: json.RawMessage(`{"k":1}`),
				UpdatedAt: baseTime, DisabledContributions: []string{"tool/a"},
			},
			Dir: "/data/ext-1",
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		if !sameExtensionPackage(base(), base()) {
			rt.Fatal("a package is not identical to itself")
		}
		if sameExtensionPackage(base(), nil) || sameExtensionPackage(nil, base()) {
			rt.Fatal("a nil package was treated as identical")
		}
		settingsMutations := []struct {
			name string
			fn   func(*extension.Extension)
		}{
			{"enabled", func(e *extension.Extension) { e.Record.Enabled = !e.Record.Enabled }},
			{"config", func(e *extension.Extension) { e.Record.Config = json.RawMessage(`{"k":2}`) }},
			{"updated_at", func(e *extension.Extension) { e.Record.UpdatedAt = baseTime.Add(time.Second) }},
			{"disabled_contributions", func(e *extension.Extension) { e.Record.DisabledContributions = nil }},
			{"pack_off", func(e *extension.Extension) { e.Record.PackOff = []string{"m1"} }},
			{"manifest", func(e *extension.Extension) { e.Manifest = &extension.Manifest{ID: "ext-1"} }},
		}
		for _, mut := range settingsMutations {
			other := base()
			mut.fn(other)
			if !sameExtensionPackage(base(), other) {
				rt.Fatalf("settings mutation %s lifted the old-runtime barrier", mut.name)
			}
		}
		identityMutations := []struct {
			name string
			fn   func(*extension.Extension)
		}{
			{"id", func(e *extension.Extension) { e.Record.ID = "ext-2" }},
			{"storage_id", func(e *extension.Extension) { e.Record.StorageID = "ext-2-storage" }},
			{"version", func(e *extension.Extension) { e.Record.Version = "1.2.4" }},
			{"previous_version", func(e *extension.Extension) { e.Record.PreviousVersion = "1.2.1" }},
			{"source", func(e *extension.Extension) { e.Record.Source = extension.SourceBuiltin }},
			{"origin", func(e *extension.Extension) { e.Record.Origin = "market-b" }},
			{"digest", func(e *extension.Extension) { e.Record.PackageDigest = "sha256:def" }},
			{"installed_at", func(e *extension.Extension) { e.Record.InstalledAt = baseTime.Add(time.Second) }},
			{"dir", func(e *extension.Extension) { e.Dir = "/data/ext-2" }},
		}
		for _, mut := range identityMutations {
			other := base()
			mut.fn(other)
			if sameExtensionPackage(base(), other) {
				rt.Fatalf("package identity mutation %s kept the old-runtime barrier", mut.name)
			}
		}

		// Drain receipts are strict: zero/partial/committing never permits cutover.
		result := extension.DrainResult{
			Drained:          rapid.Bool().Draw(rt, "drained"),
			SafeToCutover:    rapid.Bool().Draw(rt, "safe"),
			Committing:       rapid.Bool().Draw(rt, "committing"),
			Resumed:          rapid.Bool().Draw(rt, "resumed"),
			EstimatedDrainMS: rapid.IntRange(0, 1000).Draw(rt, "estimate"),
			Detail:           rapid.SampledFrom([]string{"", "ok", "busy"}).Draw(rt, "detail"),
		}
		want := result.Drained && result.SafeToCutover && !result.Committing
		if got := validPackageDrainReceipt(result); got != want {
			rt.Fatalf("validPackageDrainReceipt(%+v) = %v, want %v", result, got, want)
		}
		if validPackageDrainReceipt(extension.DrainResult{}) {
			rt.Fatal("zero drain receipt was accepted")
		}

		// Module switch: an unowned program is core-provided, an absent module
		// provider is off, and the switch decides only when owned and present.
		owned, present, switched := rapid.Bool().Draw(rt, "owned"), rapid.Bool().Draw(rt, "present"), rapid.Bool().Draw(rt, "switched")
		wantModule := !owned || present && switched
		if got := programModuleEnabled(owned, present, switched); got != wantModule {
			rt.Fatalf("programModuleEnabled(%v,%v,%v) = %v, want %v", owned, present, switched, got, wantModule)
		}

		// Only an installed, non-remote package can be uninstalled by a device.
		sources := []string{extension.SourceInstalled, extension.SourceBuiltin, extension.SourceHubJSON, "other"}
		source := rapid.SampledFrom(sources).Draw(rt, "source")
		var remote *extension.Remote
		if rapid.Bool().Draw(rt, "remote") {
			remote = &extension.Remote{}
		}
		ext := &extension.Extension{Record: extension.Record{Source: source, Remote: remote}}
		wantUninstall := source == extension.SourceInstalled && remote == nil
		if got := deviceCanUninstall(ext); got != wantUninstall {
			rt.Fatalf("deviceCanUninstall(source=%q, remote=%v) = %v, want %v", source, remote != nil, got, wantUninstall)
		}
		if deviceCanUninstall(nil) {
			rt.Fatal("deviceCanUninstall(nil) = true")
		}
	})
}
