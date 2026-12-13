package extmgr

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestBuiltinMarketUpgradeIMessageReaderContract(t *testing.T) {
	needsIMessageModule(t)
	h, phone := imessageCutoverHub(t, "")
	setUpBuiltinIMessageRow(t, h, []string{"mac"}, true)
	mid := stageOfficialIMessageMarket(t, h, phone, imessagePackageDir(t, imessageTestVersion))
	rec, entry, err := h.marketEntry(mid, imessagewire.ID)
	if err != nil || !h.builtinMarketUpgrade(rec, entry) {
		t.Fatalf("official reader not offered: %v", err)
	}
	for _, saved := range []string{`{"machines":[""]}`, `{"machines":["mac","other"]}`, `{"machines":"mac"}`} {
		if archivedReaderHandoff(entry.Parsed, json.RawMessage(saved)) {
			t.Errorf("ambiguous saved selection accepted: %s", saved)
		}
	}
	for _, change := range []func(*extension.MarketRecord){
		func(src *extension.MarketRecord) { src.Spec = "github:example/private" },
		func(src *extension.MarketRecord) { src.Signature.KeyID = "untrusted" },
		func(src *extension.MarketRecord) { src.Signature.State = extension.SigUnsigned },
	} {
		src := rec
		change(&src)
		if h.builtinMarketUpgrade(src, entry) {
			t.Fatalf("unverified source accepted: %s %v", src.Spec, src.Signature)
		}
	}
	picker := func(setting string) func(*extension.Manifest) {
		return func(manifest *extension.Manifest) {
			manifest.Configuration = bytes.Replace(manifest.Configuration, []byte(`"maxItems":1`), []byte(setting), 1)
		}
	}
	connector := func(change func(*extension.ConnectorItem)) func(*extension.Manifest) {
		return func(manifest *extension.Manifest) {
			items := manifest.Connectors()
			change(&items[0])
			manifest.Contributes["connectors"], _ = json.Marshal(items)
		}
	}
	for _, test := range []struct {
		name   string
		change func(*extension.Manifest)
	}{
		{"multiple readers", picker(`"maxItems":2`)},
		{"implicit selection", picker(`"maxItems":1,"default":["other"]`)},
		{"forced selection", picker(`"maxItems":1,"minItems":1`)},
		{"wrong picker OS", func(manifest *extension.Manifest) {
			manifest.Configuration = bytes.Replace(manifest.Configuration, []byte(`"darwin"`), []byte(`"linux"`), 1)
		}},
		{"hub HTTP", func(manifest *extension.Manifest) { manifest.Runtime.HTTP = true }},
		{"full hub", func(manifest *extension.Manifest) { manifest.Permissions = extension.Permissions{HubAPI: true} }},
		{"more scopes", func(manifest *extension.Manifest) {
			manifest.Permissions.Hub = append(manifest.Permissions.Hub, extension.ScopeMachinesPair)
		}},
		{"network", func(manifest *extension.Manifest) { manifest.Node.Permissions.Network = []string{"example.com"} }},
		{"hub network", func(manifest *extension.Manifest) { manifest.Permissions.Network = []string{"example.com"} }},
		{"no files declaration", func(manifest *extension.Manifest) { manifest.Node.Permissions.Files = false }},
		{"no privacy declaration", func(manifest *extension.Manifest) { manifest.Node.Permissions.MacOSPrivacy = false }},
		{"no archive", connector(func(item *extension.ConnectorItem) {
			item.Capabilities = slices.DeleteFunc(item.Capabilities, func(capability string) bool { return capability == "archive" })
		})},
		{"other archive", connector(func(item *extension.ConnectorItem) { item.ArchiveSources = []string{"other"} })},
		{"lost group history", connector(func(item *extension.ConnectorItem) { item.Kinds = []string{"dm"} })},
		{"send as user", connector(func(item *extension.ConnectorItem) { item.SendsAsUser = true })},
	} {
		t.Run(test.name, func(t *testing.T) {
			next := *entry
			next.Parsed = imessageLike(imessageTestVersion)
			test.change(next.Parsed)
			if h.builtinMarketUpgrade(rec, &next) || imessageTriageRulesExempt(next.Parsed, extension.Source{Kind: "market"}, true) {
				t.Fatal("incompatible reader eligible for handoff or inbox exemption")
			}
		})
	}
}

func TestBuiltinMarketUpgradeIMessageWithoutShell(t *testing.T) {
	ctx := t.Context()
	h, phone := imessageMarketHub(t)
	mid := stageOfficialIMessageMarket(t, h, phone, imessagePackageDir(t, "1.1.0"))
	rec, entry, err := h.marketEntry(mid, imessagewire.ID)
	if err != nil {
		t.Fatal(err)
	}
	store := h.store.(extension.Store)
	before := officialIMessageRow(mid, true, `{"machines":["offline-mac"]}`)
	before.Enabled = false
	if err := store.PutExtension(ctx, before); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutSetting(ctx, imessageAIKey, false); err != nil {
		t.Fatal(err)
	}
	placeIMessagePackage(t, h, imessagePackageDir(t, before.Version), before.Version)
	reg := extension.NewRegistry(h.extensions.root, store, nil, h.build.Number)
	reg.PlanGuard = h.guardExtensionPlan
	reg.TriageRulesExempt = imessageTriageRulesExempt
	h.extensions.reg = reg
	if err := reg.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if reg.CanHandoffBuiltin(before.ID) || !h.builtinMarketUpgrade(rec, entry) {
		t.Fatal("verified predecessor without a compiled-in reader must be upgradable")
	}
	bad := *entry
	bad.Parsed = imessageLike(entry.Parsed.Version)
	bad.Parsed.Node.Permissions.Network = []string{"example.com"}
	if h.builtinMarketUpgrade(rec, &bad) {
		t.Fatal("shell-less upgrade widened local access")
	}
	market, err := h.market(rec)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := reg.PreviewMarket(ctx, market, mid, entry, before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UpgradePlan(ctx, before.ID, preview.ID, preview.Digest, nil, "test"); err != nil {
		t.Fatal(err)
	}
	after := reg.SnapshotExact(before.ID).Record
	if after.Version != "1.1.0" || !after.VerifiedBuiltinPredecessor() || after.Enabled || !after.InstalledAt.Equal(before.InstalledAt) ||
		!bytes.Equal(after.Config, before.Config) || after.StorageKey() != before.StorageKey() {
		t.Fatalf("lost saved reader or installation identity: %+v", after)
	}
	if on, err := h.savedIMessageAI(ctx); err != nil || on {
		t.Fatalf("Hand to Persona was reset: on=%v err=%v", on, err)
	}
}

func TestIMessageSelectedReaderScope(t *testing.T) {
	ctx := t.Context()
	h, mac, _ := imessageNodeScopeHub(t, true)
	_, otherCalls := extensionNodeMachine(t, h, "other", "darwin", "arm64", false)
	read := func(machine string) error {
		raw := fmt.Sprintf(`{"machine":%q,"method":"connector.changes","params":{"id":"imessage","keep":"contacts","cursor":"17"}}`, machine)
		_, err := h.nodesCall(ctx, imessagewire.ID, json.RawMessage(raw))
		return err
	}
	if err := read("mac"); err != nil {
		t.Fatal(err)
	}
	reg := h.extensions.reg
	if err := reg.SetConfig(ctx, imessagewire.ID, json.RawMessage(`{"machines":[]}`), "test"); err != nil {
		t.Fatal(err)
	}
	if err := read("mac"); !permissionDenied(err) || h.imessageSurface() != nil || h.imessageContentHanded() {
		t.Fatalf("cleared selection still allows local reads: %v", err)
	}
	if err := reg.SetConfig(ctx, imessagewire.ID, mustIMessageMachinesJSON(t, "mac"), "test"); err != nil {
		t.Fatal(err)
	}
	if err := read("mac"); err != nil {
		t.Fatalf("explicitly reselecting the Mac did not restore the reader: %v", err)
	}
	for _, id := range []string{"", "missing", "other"} {
		if err := read(id); err == nil {
			t.Fatalf("allowed unselected machine %q", id)
		}
	}
	mac.mu.Lock()
	mac.info.OS = "linux"
	mac.mu.Unlock()
	if err := read("mac"); !permissionDenied(err) {
		t.Fatalf("non-Darwin reader: %v", err)
	}
	mac.mu.Lock()
	mac.info.OS, mac.online = "darwin", false
	mac.mu.Unlock()
	var failure *rpc.Error
	if err := read("mac"); !errors.As(err, &failure) || failure.Code != extensionNodeOffline {
		t.Fatalf("offline reader: %v", err)
	}
	h.fleetMu.Lock()
	delete(h.byID, "mac")
	h.fleetMu.Unlock()
	if err := read("mac"); !permissionDenied(err) {
		t.Fatalf("removed reader: %v", err)
	}
	if got := h.extensions.nodeMachines(h.imessageRow()); !slices.Equal(got, []string{"mac"}) {
		t.Fatalf("changed selection: %q", got)
	}
	for _, call := range otherCalls() {
		if call.Method == "plugin.node.call" || call.Method == "plugin.node.start" {
			t.Fatalf("contacted an unselected Mac: %+v", call)
		}
	}
}

func TestIMessageNoReaderAfterDeactivation(t *testing.T) {
	ctx := t.Context()
	h, _, _ := imessageAIHoldHub(t, imessageConnectorAnswer)
	reg := h.extensions.reg
	if !h.imessageContentHanded() {
		t.Fatal("approved package was not active")
	}
	generation, err := h.imessageArchive.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkOff := func() {
		t.Helper()
		if h.imessageSurface() != nil || h.imessageContentHanded() || h.connectorByID(imessagewire.ID) != nil {
			t.Error("reader still exposed")
		}
		if _, err := h.kbArchive(ctx, imessagewire.ID); err == nil {
			t.Error("archive still readable")
		}
		params, _ := json.Marshal(assistantwire.ArchiveFence{ID: imessagewire.ID, Generation: generation, Token: randomHex(16)})
		if _, _, err := h.AppCall(ctx, assistantwire.AppCall{AppID: assistantwire.AppConnectors, Method: assistantwire.ConnectorsArchiveBegin, Params: params}); err == nil {
			t.Error("stale reader could commit")
		}
		read := json.RawMessage(`{"machine":"mac","method":"connector.older","params":{"id":"imessage","keep":"contacts"}}`)
		if _, err := h.nodesCall(ctx, imessagewire.ID, read); err == nil {
			t.Fatal("stale reader could request history")
		}
	}
	if err := reg.SetEnabled(ctx, imessagewire.ID, false, "test"); err != nil {
		t.Fatal(err)
	}
	checkOff()
	if row := reg.SnapshotExact(imessagewire.ID); row == nil || !bytes.Equal(row.Record.Config, mustIMessageMachinesJSON(t, "mac")) {
		t.Fatal("disabling lost the selected Mac")
	}
	if err := reg.SetEnabled(ctx, imessagewire.ID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if !h.imessageContentHanded() {
		t.Fatal("re-enabling did not restore the reader")
	}
	if err := reg.Uninstall(ctx, imessagewire.ID, false, "test"); err != nil {
		t.Fatal(err)
	}
	checkOff()
}

func TestIMessageHandoffArchiveFence(t *testing.T) {
	needsIMessageModule(t)
	ctx := t.Context()
	h := newTestManager(t)
	h.store = &marketTestStore{extensionStore: newExtensionStore()}
	imessageNode(t, h, func(method string, params json.RawMessage) (any, error) {
		if method != imessagewire.MethodChanges {
			return imessageConnectorAnswer(method, params)
		}
		var request struct{ ID, Cursor, Keep string }
		if err := json.Unmarshal(params, &request); err != nil || request.ID != imessagewire.ID || request.Cursor != "17" || request.Keep != imessagewire.KeepContacts {
			return nil, fmt.Errorf("unexpected archive request: %s", params)
		}
		return json.RawMessage(`{"next":"19","batches":[{"chat":{"id":"imessage-0123456789ab"},"messages":[{"id":"19","text":"fixture"}]}]}`), nil
	})
	startTestExtensions(t, h)
	setUpBuiltinIMessageRow(t, h, []string{"mac"}, true)
	read := func() (assistantwire.ChangesResult, error) {
		params := json.RawMessage(`{"id":"imessage","cursor":"17","fence_version":1}`)
		raw, _, err := h.AppCall(ctx, assistantwire.AppCall{AppID: assistantwire.AppConnectors, Method: assistantwire.ConnectorsChanges, Params: params})
		var page assistantwire.ChangesResult
		if err == nil {
			err = json.Unmarshal(raw, &page)
		}
		return page, err
	}
	before, err := read()
	if err != nil || before.Next != "19" || len(before.Batches) != 1 || before.Batches[0].Chat.ID != "0123456789ab" || before.Generation == "" {
		t.Fatalf("archive page: %+v %v", before, err)
	}
	phone := deviceToken("dev_phone", roleFull)
	if code, out := imessagePutAI(t, h, false); code != 200 {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if page, err := read(); err == nil || len(page.Batches) != 0 || page.Next != "" {
		t.Fatalf("revoked archive read: %+v %v", page, err)
	}
	mid := stageOfficialIMessageMarket(t, h, phone, imessagePackageDir(t, imessageTestVersion))
	handoffIMessage(t, h, phone, mid)
	if code, out := imessagePutAI(t, h, true); code != 200 {
		t.Fatalf("resume: %d %v", code, out)
	}
	token := randomHex(16)
	fence := func(method, generation string) error {
		params, _ := json.Marshal(assistantwire.ArchiveFence{ID: imessagewire.ID, Generation: generation, Token: token})
		_, _, err := h.AppCall(ctx, assistantwire.AppCall{AppID: assistantwire.AppConnectors, Method: method, Params: params})
		return err
	}
	if err := fence(assistantwire.ConnectorsArchiveBegin, before.Generation); !errors.Is(err, errIMessageArchiveRetired) {
		t.Fatalf("pre-revocation page admitted after handoff: %v", err)
	}
	current, err := h.imessageArchive.snapshot(ctx)
	if err != nil || current == before.Generation {
		t.Fatalf("no new archive generation: %v", err)
	}
	for _, method := range []string{assistantwire.ConnectorsArchiveBegin, assistantwire.ConnectorsArchiveEnd} {
		if err := fence(method, current); err != nil {
			t.Fatalf("current reader %s: %v", method, err)
		}
	}
}
