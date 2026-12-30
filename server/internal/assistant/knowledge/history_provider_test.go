//go:build !persona_core_only && !persona_without_knowledge_history && !persona_without_knowledge_ui

package knowledge

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/knowledge-history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/knowledgeuihost/historyadapt"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// Link only the importer. The knowledge tests provide their own connector ports.
func init() {
	const id = knowledgeuihost.ModuleID
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module: id, Subcommand: id, Manifest: kbhistory.Manifest, Locales: kbhistory.Locales,
		Run: kbhistory.Run, EnabledByDefault: true,
	})
}

// With no matching market package a wake must leave the plan untouched.
func TestHistoryWakeWithoutMarketPostgres(t *testing.T) {
	const id = knowledgeuihost.ModuleID
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	store, err := db.Open(ctx, newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	check(err)
	t.Cleanup(store.Close)
	lease, err := store.AcquireManagerWriterLease(ctx, "history-import", 5*time.Minute)
	check(err)
	store.SetWriterLease(lease)
	dir, err := os.MkdirTemp("", "history-")
	check(err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	manager := extmgr.New(extmgr.Options{
		Dir: dir, Store: store, Modules: moduleswitch.Off("lark"),
		Config:               &extmgr.Config{Token: rand.Text(), Listen: ":18660", PublicURL: "http://hub.example:18660"},
		BuiltinModuleAliases: []string{id},
		BuiltinBootstraps:    map[string]extension.BuiltinBootstrap{id: db.BootstrapDefaultOnBuiltin},
	})
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- manager.Run(run) }()
	t.Cleanup(func() { cancel(); check(<-done) })
	select {
	case <-manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("extension manager did not start")
	}
	h := newKBCheckpointHarness(t)
	h.s.controls, h.s.dispatch = historyadapt.New(knowledgeUIHost{h.s})
	h.s.BindExtensions(manager)
	h.f.logf = t.Logf
	index := false
	h.f.hello.KB.History.Sources[0].NeedsSearchIndex = &index
	h.writeApprovedPlan([]connectorwire.HistoryChat{{ID: "thread", Kind: "dm", Name: "Example"}}, time.Now().UTC())
	h.f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		return assistantwire.Archives{Archives: []assistantwire.ArchiveSource{{ID: "example", History: true, HistoryFill: "local"}}}, nil
	})
	change := func(state assistantwire.ModuleSwitchState) {
		t.Helper()
		check(manager.SwitchModuleAlias(ctx, assistantwire.ModuleSwitchUpdate{Module: id, State: state}, "owner"))
		if h.s.HistoryAvailable(ctx) != (state == "enabled") {
			t.Fatalf("wrong importer availability after %s", state)
		}
	}
	calls := 0
	h.f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsHistory, func(json.RawMessage) (any, error) { calls++; return connectorwire.HistoryPage{}, nil })
	change("enabled")
	status, err := h.s.HistoryTool(ctx, "kb_history_status", nil)
	check(err)
	if !strings.Contains(status, i18n.T(h.f.Lang(ctx), "assistant-kb_history.step_update")) || !strings.Contains(status, "example") {
		t.Fatal("missing update or progress", status)
	}
	h.s.kbHistoryRound(ctx)
	h.s.kbHistoryRound(ctx)
	if notices := h.f.Pushes(); len(notices) != 1 || notices[0].Body != i18n.T(h.f.Lang(ctx), "assistant-kb_history.step_update") {
		t.Fatalf("update notice: %+v", notices)
	}
	change("disabled")
	h.s.HistoryWake()
	h.s.kbHistoryRound(ctx)
	h.s.controls, h.s.dispatch = historyadapt.New(knowledgeUIHost{h.s})
	h.s.kbHistoryRound(ctx)
	if _, ok := h.e.Store.Chat("example-thread"); ok || calls != 0 || len(h.f.Pushes()) != 1 {
		t.Fatalf("unexpected history calls %d", calls)
	}
	if status, err := h.s.HistoryTool(ctx, "kb_history_status", nil); err != nil || !strings.Contains(status, "example") {
		t.Fatal(status, err)
	}
	if _, err := h.s.HistoryTool(ctx, "kb_history_stop", nil); err != nil {
		t.Fatal(err)
	}
	assets, err := (knowledgeUIHost{h.s}).HistoryAssets(ctx)
	check(err)
	if _, ok := assets.ReadStop(); !ok {
		t.Fatal("disabled importer prevented stop")
	}
}

func TestHistoryWakeStartupFailures(t *testing.T) {
	h := newKBCheckpointHarness(t)
	ctx := t.Context()
	h.s.controls, h.s.dispatch = historyadapt.New(knowledgeUIHost{h.s})
	h.writeApprovedPlan([]connectorwire.HistoryChat{{ID: "thread", Kind: "dm", Name: "Example"}}, time.Now().UTC())
	var failure error
	h.s.BindHistory(func(context.Context) (context.Context, context.CancelFunc, knowledgeuihost.Installation, error) {
		return nil, nil, nil, failure
	})
	for _, err := range []error{extmgr.ErrNoProvider, context.DeadlineExceeded, i18n.Err("hub-extension_sandbox.start_retrying", i18n.Args{"why": "probe"})} {
		failure = err
		h.s.kbHistoryRound(ctx)
	}
	if got := h.f.Pushes(); len(got) != 0 {
		t.Fatal("temporary startup notice", got)
	}
	for i, tc := range []struct{ reason, notice string }{
		{"extension-status.sandbox_required", "extension-status.sandbox_required"},
		{"hub-extension_sandbox.start_blocked", "assistant-kb_history.step_sandbox"},
	} {
		failure = i18n.Err(tc.reason, i18n.Args{"why": "probe"})
		h.s.kbHistoryRound(ctx)
		h.s.kbHistoryRound(ctx)
		if got := h.f.Pushes(); len(got) != i+1 || got[i].Body != i18n.T(h.f.Lang(ctx), tc.notice) || h.s.HistoryAvailable(ctx) {
			t.Fatal("sandbox refusal", got)
		}
		if status, err := h.s.HistoryTool(ctx, "kb_history_status", nil); err != nil || !strings.Contains(status, "example") {
			t.Fatal("sandbox hid progress", status, err)
		}
	}
	if _, err := h.s.HistoryTool(ctx, "kb_history_stop", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := kb.ReadHistoryStop(h.e.Store.Dir); !ok {
		t.Fatal("sandbox blocked owner stop")
	}
}
