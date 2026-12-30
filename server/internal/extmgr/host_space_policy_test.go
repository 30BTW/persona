package extmgr

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/exttools/exttoolstest"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/spacetools"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInstallationScopeWithoutRegistryFailsClosed(t *testing.T) {
	h := &Manager{}
	if scope, ok := h.InstallationScope(healthhost.ProviderID); ok || scope != "" {
		t.Fatalf("nil registry scope = %q ok=%v", scope, ok)
	}
}

// TestHostManagedToolOffersExecutionWithoutManifestDeclaration covers the hub-owned name/definition model: the
// composition supplies a host tool for the active runtime, so it participates in ToolOffers, access classification
// and the write-approval pipeline, but AgentTools emits no duplicate definition (the assistant owns the prompt schema).
func TestHostManagedToolOffersExecutionWithoutManifestDeclaration(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)

	const (
		readName  = "mcptest_hostread"
		writeName = "mcptest_hostwrite"
	)
	admit := true
	h.opts.HostTools = func(extensionID string) []HostToolDecl {
		if extensionID != "mcptest" {
			return nil
		}
		return []HostToolDecl{
			{ID: readName, Access: wire.MCPToolAccessRead},
			{ID: writeName, Access: wire.MCPToolAccessWrite},
		}
	}
	h.opts.HostSpaceBound = func(extensionID, toolID string) bool {
		return extensionID == "mcptest" && (toolID == readName || toolID == writeName)
	}
	h.opts.HostSpaceAdmit = func(_ context.Context, extensionID, toolID string, _ exttools.SpaceCall, _ exttools.SpaceBinding) bool {
		if extensionID != "mcptest" || (toolID != readName && toolID != writeName) {
			return false
		}
		return admit
	}

	waitLong(t, "host-managed offers resolve", func() bool {
		return h.ExtensionAssistantTool(readName) && h.ExtensionAssistantTool(writeName)
	})

	var hostManaged []offeredTool
	for _, tool := range h.offeredTools(t.Context()) {
		if tool.hostManaged {
			hostManaged = append(hostManaged, tool)
		}
	}
	if len(hostManaged) != 2 {
		t.Fatalf("host-managed offers = %d, want 2: %+v", len(hostManaged), hostManaged)
	}
	for _, tool := range hostManaged {
		if string(tool.item.ID) == writeName && tool.item.Access != wire.MCPToolAccessWrite {
			t.Fatalf("write access = %q", tool.item.Access)
		}
	}

	_, assistantOnly := h.AgentTools(t.Context(), true)
	if mcpTestHasTool(assistantOnly, readName) || mcpTestHasTool(assistantOnly, writeName) {
		t.Fatalf("AgentTools must not emit definitions for host-owned tools: %v", assistantOnly)
	}
	if known, readOnly := h.ToolAccess(readName); !known || !readOnly {
		t.Fatalf("ToolAccess(%s) = (%v,%v), want known read", readName, known, readOnly)
	}
	if known, readOnly := h.ToolAccess(writeName); !known || readOnly {
		t.Fatalf("ToolAccess(%s) = (%v,%v), want known write", writeName, known, readOnly)
	}

	provider := h.extensions.reg.SnapshotExact("mcptest")
	if provider == nil {
		t.Fatal("mcptest snapshot missing")
	}
	scope := db.ExtensionInstallationScope(provider.Record.StorageKey(), provider.Record.InstalledAt)
	binding := exttools.NewSpaceBinding(identity.SpaceHealth, identity.SpaceHealth, "mcptest", scope)
	offers := h.ToolOffers()
	_, ok := offers[readName]
	if !ok {
		t.Fatal("ToolOffers missing host read tool")
	}
	healthCall := exttools.NewSpaceCall(true, identity.SpaceHealth, true, "conv-1", false, false)
	if !exttools.SpaceCallAllowed(t.Context(), h, healthCall, readName, binding) {
		t.Fatal("claimed health conversation must admit the host tool")
	}
	mainCall := exttools.NewSpaceCall(true, "", false, "conv-1", false, false)
	if exttools.SpaceCallAllowed(t.Context(), h, mainCall, readName, binding) {
		t.Fatal("main chat must not admit a host space tool")
	}
	agentCall := exttools.NewSpaceCall(false, identity.SpaceHealth, true, "agent-1", false, false)
	if exttools.SpaceCallAllowed(t.Context(), h, agentCall, readName, binding) {
		t.Fatal("coding Agent must not receive a host space tool")
	}
	admit = false
	if exttools.SpaceCallAllowed(t.Context(), h, healthCall, readName, binding) {
		t.Fatal("a false domain admission must deny even with a valid binding")
	}
}

type spaceClaim struct {
	*testClaimedPolicy
	status modapi.InstallationProviderStatus
}

func (c *spaceClaim) ModuleProviderStatus(context.Context) (modapi.InstallationProviderStatus, error) {
	return c.status, nil
}
func (c *spaceClaim) WorkspaceSpace(modapi.InstallationProviderStatus) (string, bool) {
	return "vault", true
}

func TestProtectedToolClaimSnapshot(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)
	ctx := t.Context()
	const name = "mcptest_find"
	// Start the ordinary lazy fixture before taking the claim.
	if r, ok := h.CallTool(ctx, "server", "c", name, json.RawMessage(`{}`), true); !ok || r.IsError {
		t.Fatal(r)
	}
	p := h.extensions.reg.SnapshotExact("mcptest")
	hp := h.extensions.runtimeAt("mcptest")
	release := hp.proc.Hold()
	defer release()
	provider := &modapi.InstallationProvider{Extension: p.Record.ID, StorageKey: p.Record.StorageKey(), SpaceID: "storage",
		InstallationGeneration: p.Record.InstalledAt.UnixMicro(), Identity: claimedProviderIdentity("manager", p)}
	provider.Identity.Run = strconv.FormatUint(hp.proc.Generation(), 10)
	c := &spaceClaim{&testClaimedPolicy{contract: modapi.ClaimedModuleContract{ID: "mcptest"}},
		modapi.InstallationProviderStatus{Authority: modapi.ModuleOwnershipClaimed, Epoch: 1, Matched: true, Enabled: true, Active: true, Provider: provider}}
	gate := spacetools.New(c, c, nil, nil, h.currentToolProcess, nil)
	b := connector.NewSpaceBinding("vault", "vault", p.Record.ID, provider.Identity.InstallationScope)
	scope := spacetools.FromContext(connector.WithSpaceToolCallScope(ctx, true, "vault", true, false, "c", b), true)
	if _, ok := gate.Dispatch(ctx, scope, p, "mcptest_missing", true, "c"); ok {
		t.Fatal("undeclared tool accepted")
	}
	for _, key := range []*bool{&c.status.Active, &c.status.Enabled, &c.status.Matched} {
		*key = false
		if _, ok := gate.Dispatch(ctx, scope, p, name, true, "c"); ok {
			t.Fatal("inactive provider accepted")
		}
		*key = true
	}
	c.status.Authority = modapi.ModuleOwnershipFrozen
	if _, ok := gate.Dispatch(ctx, scope, p, name, true, "c"); ok {
		t.Fatal("frozen provider accepted")
	}
	c.status.Authority = modapi.ModuleOwnershipClaimed
	bad := connector.NewSpaceBinding("vault", "other", p.Record.ID, provider.Identity.InstallationScope)
	if _, ok := gate.Admit(ctx, p, name, exttools.NewSpaceCall(true, "vault", true, "c", false, false), bad); ok {
		t.Fatal("wrong kind accepted")
	}
	resolve := func() (spacetools.Run, bool) { return gate.Dispatch(ctx, scope, p, name, true, "c") }
	run, ok := resolve()
	if !ok {
		t.Fatal("live claimed declaration denied")
	}
	var result wire.MCPToolCallResult
	if err := run.Call(ctx, hp.proc, "mcp_tools.call", wire.MCPToolCallParams{Contribution: name, Args: wire.MCPToolArguments(`{}`)}, &result); err != nil || result.Text != "found: {}" {
		t.Fatalf("read: %+v %v", result, err)
	}
	if err := run.Call(ctx, &host.Proc{}, "mcp_tools.call", nil, nil); err == nil {
		t.Fatal("replacement process accepted")
	}
	c.status.Epoch++
	if next, ok := resolve(); !ok || next == run {
		t.Fatal("approval survived a claim change")
	}
	provider.InstallationGeneration++
	if _, ok := resolve(); ok {
		t.Fatal("same-version reinstall accepted")
	}
	provider.InstallationGeneration--
	c.status.Matched = false
	if _, ok := resolve(); ok {
		t.Fatal("revoked grants accepted")
	}
	c.status.Matched = true
	if err := h.extensions.reg.SetContribution(ctx, "mcptest", "mcp_tools", name, false, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, ok := resolve(); ok {
		t.Fatal("withdrawn declaration accepted")
	}
}

func TestSignedOwnerReservedFamilyTools(t *testing.T) {
	h := newTestManager(t)
	store := &claimedSpaceStore{newExtensionStore(), "storage"}
	h.store, h.opts.Store = store, store
	claim := &spaceClaim{testClaimedPolicy: &testClaimedPolicy{contract: modapi.ClaimedModuleContract{ID: "mcptest"}}}
	h.opts.ClaimedModule = claim
	h.opts.HostTools = func(id string) []HostToolDecl {
		if id == "mcptest" {
			return []HostToolDecl{{ID: "mcptest_host", Access: wire.MCPToolAccessRead}}
		}
		return nil
	}
	startTestExtensions(t, h)
	key := newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)
	manifest := strings.Replace(mcpToolsTestManifest(runtime.GOOS+"-"+runtime.GOARCH), `"plugin_protocol": 1`, `"extension_protocol":1,"persona":">=202612310000"`, 1)
	dir := declarativePackage(t, strings.Replace(manifest, "mcptest_err", "mcptest_project_projection", 1))
	log := filepath.Join(t.TempDir(), "calls")
	exttoolstest.WriteMCPLauncher(t, dir, log, mcpWriteDoLogPath(log), "")
	p := installSignedDir(t, h, key, "mcptest", dir)
	waitLong(t, "installed runtime", func() bool { return h.extensions.runtimeAt("mcptest") != nil })
	proc := h.extensions.runtimeAt("mcptest").proc
	release := proc.Hold()
	defer release()
	waitLong(t, "ready runtime", proc.Ready)
	claim.ownership = modapi.ModuleOwnership{State: modapi.ModuleOwnershipClaimed, Epoch: 1,
		Target:   modapi.ClaimedInstallationTarget{Extension: "mcptest", StorageKey: p.Record.StorageKey(), SpaceID: "storage", InstallationGeneration: p.Record.InstalledAt.UnixMicro()},
		Evidence: modapi.PackageEvidence{PackageVersion: p.Record.Version, PackageDigest: p.Record.PackageDigest}}
	if status, err := h.ModuleProviderStatus(t.Context()); err != nil || !status.Writes() {
		t.Fatalf("unverified installation: %+v %v", status, err)
	}
	if rows, err := h.WorkspacePublications(t.Context()); err != nil || len(rows) != 0 {
		t.Fatalf("private workspace projection escaped: %v %v", rows, err)
	}
	scope, _ := h.InstallationScope("mcptest")
	checkProtectedCalls(t, h, log, connector.NewSpaceBinding("vault", "vault", "mcptest", scope), func() { claim.ownership.Epoch++ })
}

func TestProtectedManifestToolCalls(t *testing.T) {
	h, _ := extensionTestHub(t)
	log := installMCPToolsExtension(t, h)
	ctx := t.Context()
	p := h.extensions.reg.SnapshotExact("mcptest")
	if err := h.extensions.setWriteApproval(ctx, p, true, "owner"); err != nil {
		t.Fatal(err)
	}
	if !h.extensions.skipWriteApproval(ctx, p) {
		t.Fatal("ordinary writes must honor the preference")
	}
	scope, _ := h.InstallationScope("mcptest")
	binding := connector.NewSpaceBinding("vault", "vault", "mcptest", scope)
	live := true
	h.opts.HostSpaceBound = func(id, name string) bool { return id == "mcptest" }
	h.opts.HostSpaceAdmit = func(_ context.Context, id, name string, call exttools.SpaceCall, b connector.SpaceBinding) bool {
		return live && b == binding && call.SessionID() == "c"
	}
	checkProtectedCalls(t, h, log, binding, func() { live = false })
}

func checkProtectedCalls(t *testing.T, h *Manager, log string, binding connector.SpaceBinding, revoke func()) {
	t.Helper()
	ctx := t.Context()
	p, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch("mcptest")
	owner := connector.WithSpaceToolCallScope(ctx, true, "vault", true, false, "c", binding)
	for _, other := range []context.Context{ctx,
		connector.WithSpaceToolCallScope(ctx, true, "", true, false, "c", binding),
		connector.WithSpaceToolCallScope(ctx, true, "work", true, false, "c", binding),
		connector.WithSpaceToolCallScope(ctx, false, "vault", true, false, "c", binding),
		connector.WithSpaceToolCallScope(ctx, true, "vault", true, true, "c", binding),
		connector.WithSpaceToolCallScope(ctx, true, "vault", false, false, "c", binding),
	} {
		agents, private := h.AgentTools(other, true)
		for _, name := range []string{"mcptest_find", "mcptest_shared", "mcptest_save"} {
			if mcpTestHasTool(agents, name) || mcpTestHasTool(private, name) {
				t.Fatalf("unauthorized listing of %s", name)
			}
			if res, ok := h.CallTool(other, "server", "c", name, json.RawMessage(`{}`), true); !ok || !res.IsError {
				t.Fatalf("unauthorized call to %s", name)
			}
		}
	}
	if _, handled := h.CallTool(owner, "node", "c", "mcptest_shared", nil, false); handled {
		t.Fatal("agent received a protected agents:true tool")
	}
	_, listed := h.AgentTools(owner, true)
	if !mcpTestHasTool(listed, "mcptest_find") || !mcpTestHasTool(listed, "mcptest_save") {
		t.Fatal("missing protected tools")
	}
	if res, ok := h.CallTool(owner, "server", "c", "mcptest_find", json.RawMessage(`{}`), true); !ok || res.IsError {
		t.Fatal(res)
	}
	slot := Installation{host: h, provider: p, epoch: epoch}
	if slot.activeRuntime() == nil {
		t.Fatal("expected a serving installation")
	}
	if _, ok := slot.ReadTool(owner, "mcptest_find"); ok || !slot.CallReadTool(owner, "server", "c", "mcptest_find", nil, true).IsError {
		t.Fatal("direct read bypass")
	}
	if _, ok := h.ReadOffers(owner)["mcptest_find"]; ok {
		t.Fatal("delegation bypass")
	}
	if h.extensions.skipWriteApproval(ctx, p) || h.hasSkippableWriteTools(p) {
		t.Fatal("skip still available")
	}
	cards := 0
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		cards++
		if !ix.Private || !op.OwnerOnly || op.OutwardUserConfirmable {
			t.Fatal("protected card may be auto-approved")
		}
		if cards == 5 {
			revoke()
		}
		allow := true
		answer := proto.Resolution{Allow: &allow, Remembered: cards == 3}
		if cards == 4 {
			answer.AnsweredBy = proto.AnsweredByAssistant
		}
		text, err := op.Apply(t.Context(), answer)
		return approval.Outcome{Text: text}, err
	}
	for i, name := range []string{"mcptest_save", "mcptest_manage", "mcptest_save", "mcptest_save", "mcptest_save"} {
		r, ok := h.CallTool(owner, "server", "c", name, json.RawMessage(`{"action":"list"}`), true)
		if !ok || r.IsError != (i >= 2) || cards != i+1 {
			t.Fatalf("%s cards=%d result=%+v", name, cards, r)
		}
	}
	if ids := countMCPWriteRequestIDs(t, mcpWriteDoLogPath(log)); len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("do requests %v", ids)
	}
}
