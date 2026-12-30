//go:build !persona_core_only && !persona_without_knowledge_history && !persona_without_knowledge_ui

package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// Install the actual standalone binary through the signed catalog, including
// a process restart on each side of the handoff. Never grant access to KB data.
func TestHistoryHandoffPostgres(t *testing.T) {
	const id = knowledgeuihost.ModuleID
	ctx := t.Context()
	h := providerHost(t, id)
	h.opts.BuiltinBootstraps = map[string]extension.BuiltinBootstrap{id: settings.BuiltinBootstraps(nil)[id]}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	store := h.store.(*db.DB)
	lease, err := store.AcquireManagerWriterLease(ctx, "history-test", 15*time.Minute)
	check(err)
	store.SetWriterLease(lease)
	h.build.Number = 202612300000
	startTestExtensions(t, h)
	h.extensions.sandboxes.noDefault = false
	reg := h.extensions.reg
	restart := func() {
		reg = restartExtensions(h)
		h.extensions.sandboxes.noDefault = false
		h.startExtensions(ctx)
	}
	disabled := func() {
		t.Helper()
		slot, err := h.BuiltinInstallation(ctx, id)
		check(err)
		if slot.Enabled() || h.extensions.runtimeAt(id) != nil && h.extensions.runtimeAt(id).proc != nil {
			t.Fatal("disabled history still has a producer")
		}
		if _, _, err := slot.BindAPI(ctx, id); err == nil {
			t.Fatal("disabled installation accepted work")
		}
	}
	change := func(state assistantwire.ModuleSwitchState) {
		t.Helper()
		check(h.SwitchModuleAlias(ctx, assistantwire.ModuleSwitchUpdate{Module: id, State: state}, "owner"))
	}
	active := func(source string) context.Context {
		t.Helper()
		if !h.waitForAlias(ctx, id) {
			t.Fatalf("history runtime not ready: %+v", reg.SnapshotExact(id).Problem)
		}
		slot, err := h.BuiltinInstallation(ctx, id)
		check(err)
		row := slot.provider.Record
		if row.Source != source || !row.TrustedBuiltin() || row.Granted.FullHub() || len(row.Granted.Hub) != 0 || row.Granted.Storage != nil {
			t.Fatalf("unexpected %s authority", row.Source)
		}
		run, release, err := slot.BindAPI(ctx, id)
		check(err)
		t.Cleanup(release)
		var reply struct{ Op string }
		_, err = slot.CallJSON(run, http.MethodPost, "/step", json.RawMessage(`{"v":2,"round":"probe","seq":0,"kind":"probe","now":"2026-01-01T00:00:00Z"}`), "", &reply)
		if source == extension.SourceBuiltin {
			if code, _ := AnswerStatus(err); code != http.StatusUpgradeRequired {
				t.Fatalf("expected update prompt: %v", err)
			}
		} else if err != nil || reply.Op != "done" {
			t.Fatalf("market step: %s %v", reply.Op, err)
		}
		return run
	}
	retired := func(run context.Context) {
		t.Helper()
		select {
		case <-run.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("old history work was not cancelled")
		}
	}
	first := reg.SnapshotExact(id).Record
	run := active(extension.SourceBuiltin)
	dir := t.TempDir()
	binary := filepath.Join(dir, "bin", id+"-"+extension.Platform())
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	build.Dir = "../../../extensions/knowledge-history"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %s: %v", out, err)
	}
	manifest, err := exec.CommandContext(ctx, binary, "manifest").Output()
	check(err)
	check(os.WriteFile(filepath.Join(dir, extension.ManifestFile), manifest, 0600))
	if _, err := reg.Preview(ctx, "dir:"+dir, id); err == nil {
		t.Fatal("unsigned package took over")
	}
	mid := stageOfficialVoice(t, h, deviceToken("dev_phone", roleFull), dir)
	oldKeys := officialMarketKeys
	officialMarketKeys = []string{keyIDOf(extension.Official.SigningKey)}
	t.Cleanup(func() { officialMarketKeys = oldKeys })
	record, entry, err := h.marketEntry(mid, id)
	check(err)
	market, err := h.market(record)
	check(err)
	handoff := func() {
		t.Helper()
		check(h.marketsLoad(ctx))
		preview, err := reg.PreviewMarket(ctx, market, mid, entry, id)
		check(err)
		_, err = reg.UpgradePlan(ctx, id, preview.ID, preview.Digest, nil, "owner")
		check(err)
	}
	check(h.marketsLoad(ctx))
	upgrades := h.extensionUpgrades()
	upgrades.upgrade(ctx)
	waitLong(t, "automatic handoff", func() bool {
		s, err := upgrades.settingsForTest(ctx)
		return err == nil && s.Last[id].Kind == "upgraded"
	})
	if got := reg.SnapshotExact(id).Record; !got.VerifiedBuiltinPredecessor() || got.InstalledAt.UnixMicro() != first.InstalledAt.UnixMicro() {
		t.Fatal("automatic handoff lost identity")
	}
	retired(run)
	run = active(extension.SourceInstalled)
	restart()
	retired(run)
	run = active(extension.SourceInstalled)
	_, err = reg.Rollback(ctx, id, "owner")
	check(err)
	retired(run)
	run = active(extension.SourceBuiltin)
	change("disabled")
	retired(run)
	restart()
	h.extensionUpgrades().upgrade(ctx)
	disabled()
	change("enabled")
	run = active(extension.SourceBuiltin)
	for _, keep := range []bool{true, false} {
		handoff()
		retired(run)
		run = active(extension.SourceInstalled)
		check(reg.Uninstall(ctx, id, keep, "owner"))
		retired(run)
		disabled()
		restart()
		disabled()
		change("enabled")
		run = active(extension.SourceBuiltin)
	}
}
