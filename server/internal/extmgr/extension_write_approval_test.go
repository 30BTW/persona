package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMCPWriteApprovalDefaultRequiresCard(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	waitLong(t, "mcptest_save offered", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})
	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)
	code, detail := call(t, mux, "GET", "/api/v1/extensions/mcptest/-/", phone, "")
	if code != 200 || detail["skip_write_approval"] != false {
		t.Fatalf("default GET detail: code=%d skip_write_approval=%v, want 200 false", code, detail["skip_write_approval"])
	}
	prepared, _ := approveMCPWritePrepared(t, h, i18n.En)
	res, handled := h.CallTool(t.Context(), "server", "sess-default", "mcptest_save", json.RawMessage(`{"title":"note"}`), true)
	if !handled || res.IsError || mcpToolResultText(res) != "saved" {
		t.Fatalf("default call = handled:%v %+v", handled, res)
	}
	if *prepared != 1 {
		t.Fatalf("AskPrepared calls = %d, want 1 when skip_write_approval is off", *prepared)
	}
	if ids := countMCPWriteRequestIDs(t, doLog); len(ids) != 1 {
		t.Fatalf("do request ids = %v, want 1", ids)
	}
}

func TestMCPWriteApprovalSkipRunsDescribeRecheckAndDoWithoutCard(t *testing.T) {
	h, store := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	waitLong(t, "mcptest_save offered", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})

	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)
	code, detail := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/write-approval", phone, `{"skip":true}`)
	if code != 200 || detail["skip_write_approval"] != true {
		t.Fatalf("PUT write-approval true: code=%d skip_write_approval=%v detail=%v", code, detail["skip_write_approval"], detail)
	}

	// Verify audit entry recorded.
	audits := store.audits()
	foundAudit := false
	for _, a := range audits {
		if a.plugin == "mcptest" && a.action == auditExtensionWriteApproval && a.actor == "device:dev_phone" {
			var d map[string]any
			if err := json.Unmarshal(a.detail, &d); err == nil && d["skip"] == true {
				foundAudit = true
			}
		}
	}
	if !foundAudit {
		t.Fatalf("expected %s audit entry with skip:true, got %+v", auditExtensionWriteApproval, audits)
	}

	// Ordinary write tool skips the approval card, runs describe -> recheck -> do once.
	var cardCalls int
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		cardCalls++
		return approval.Outcome{}, fmt.Errorf("unexpected card for %s", ix.ToolName)
	}
	res, handled := h.CallTool(t.Context(), "server", "sess-skip", "mcptest_save", json.RawMessage(`{"title":"note"}`), true)
	if !handled || res.IsError {
		t.Fatalf("skipped write = handled:%v %+v", handled, res)
	}
	if got := mcpToolResultText(res); got != "saved" {
		t.Fatalf("skipped write text = %q, want saved", got)
	}
	if cardCalls != 0 {
		t.Fatalf("AskPrepared calls = %d, want 0 when skip_write_approval is on", cardCalls)
	}
	ids := countMCPWriteRequestIDs(t, doLog)
	if len(ids) != 1 || !mcpWriteRequestIDRe.MatchString(ids[0]) {
		t.Fatalf("do request ids = %v, want 1 valid mt_ id", ids)
	}

	// Describe failure still refuses before do even when skip_write_approval is on.
	resBad, handled := h.CallTool(t.Context(), "server", "sess-skip-bad", "mcptest_bad", json.RawMessage(`{}`), true)
	if !handled || !resBad.IsError {
		t.Fatalf("describe failure with skip on must refuse: handled=%v %+v", handled, resBad)
	}
	if ids := countMCPWriteRequestIDs(t, doLog); len(ids) != 1 {
		t.Fatalf("describe failure must not invoke do; ids=%v", ids)
	}

	// Turning it back off restores per-call approval cards.
	code, detail = call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/write-approval", phone, `{"skip":false}`)
	if code != 200 || detail["skip_write_approval"] != false {
		t.Fatalf("PUT write-approval false: code=%d skip_write_approval=%v", code, detail["skip_write_approval"])
	}
	prepared, _ := approveMCPWritePrepared(t, h, i18n.En)
	res2, handled := h.CallTool(t.Context(), "server", "sess-ask-again", "mcptest_save", json.RawMessage(`{"title":"note2"}`), true)
	if !handled || res2.IsError {
		t.Fatalf("re-enabled card write = handled:%v %+v", handled, res2)
	}
	if *prepared != 1 {
		t.Fatalf("AskPrepared calls after turning skip off = %d, want 1", *prepared)
	}
}

func TestMCPWriteApprovalSkipNeverBypassesOutwardWrites(t *testing.T) {
	h, _ := installMCPOutwardExtension(t)
	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)

	// Extension declares both outward (mcptest_send, mcptest_mail) and non-outward (mcptest_save) write tools.
	code, detail := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/write-approval", phone, `{"skip":true}`)
	if code != 200 || detail["skip_write_approval"] != true {
		t.Fatalf("PUT write-approval true: code=%d detail=%v", code, detail)
	}

	var outwardCards int
	var gotOp approval.Operation
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		outwardCards++
		gotOp = op
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
		return approval.Outcome{Text: text}, err
	}

	// Non-outward write skips the card.
	resSave, handled := h.CallTool(t.Context(), "server", "sess-outward-skip", "mcptest_save", json.RawMessage(`{"title":"local"}`), true)
	if !handled || resSave.IsError {
		t.Fatalf("non-outward write failed: handled=%v %+v", handled, resSave)
	}
	if outwardCards != 0 {
		t.Fatalf("non-outward write opened %d cards, want 0", outwardCards)
	}

	// Outward write (audience: human_external) still puts up an owner-only card.
	resSend, handled := h.CallTool(t.Context(), "server", "sess-outward-skip", "mcptest_send", json.RawMessage(`{"to":"design","text":"hello"}`), true)
	if !handled || resSend.IsError {
		t.Fatalf("outward write failed: handled=%v %+v", handled, resSend)
	}
	if outwardCards != 1 || !gotOp.OwnerOnly {
		t.Fatalf("outward write cards=%d OwnerOnly=%v, want 1 and true", outwardCards, gotOp.OwnerOnly)
	}
}

func TestWriteApprovalRouteAuthorizationAndValidation(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)
	// Also install an extension with only read tools and no write tools.
	readOnlyManifest := fmt.Sprintf(`{
  "manifest_version": 1,
  "id": "readext",
  "name": "Read Only Ext",
  "version": "1.0.0",
  "engines": {"plugin_protocol": 1},
  "activation_events": ["on_call"],
  "runtime": {"command": {%q: "mcptest"}},
  "contributes": {"mcp_tools": [
    {"id": "readext_find", "description": "Find.", "access": "read",
     "input_schema": {"type": "object", "properties": {}}}
  ]}
}`, runtime.GOOS+"-"+runtime.GOARCH)
	installMCPManifest(t, h, readOnlyManifest)

	// And an extension whose only write tool is outward (human_external): not eligible for skip_write_approval.
	outwardOnlyManifest := fmt.Sprintf(`{
  "manifest_version": 1,
  "id": "outonly",
  "name": "Outward Only Ext",
  "version": "1.0.0",
  "engines": {"plugin_protocol": 1},
  "activation_events": ["on_call"],
  "runtime": {"command": {%q: "mcptest"}},
  "contributes": {"mcp_tools": [
    {"id": "outonly_send", "description": "Send.", "access": "write",
     "audience": "human_external", "visible_text_fields": ["text"],
     "input_schema": {"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"]}}
  ]}
}`, runtime.GOOS+"-"+runtime.GOARCH)
	installMCPManifest(t, h, outwardOnlyManifest)

	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)
	watch := deviceToken("dev_watch", roleAnswer)

	// Answer-only device is rejected with 403.
	if code, _ := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/write-approval", watch, `{"skip":true}`); code != 403 {
		t.Fatalf("answer-only device PUT = %d, want 403", code)
	}

	// An extension principal (even with roleFull) is rejected with 403.
	req := httptest.NewRequest(http.MethodPut, "/api/v1/extensions/mcptest/-/write-approval", strings.NewReader(`{"skip":true}`))
	req = req.WithContext(withPrincipal(req.Context(), principal{ID: "ext_mcptest", Role: roleFull, Extension: "mcptest"}))
	rec := httptest.NewRecorder()
	h.apiMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("extension principal PUT = %d, want 403", rec.Code)
	}

	// Unknown extension is 404.
	if code, _ := call(t, mux, "PUT", "/api/v1/extensions/does-not-exist/-/write-approval", phone, `{"skip":true}`); code != 404 {
		t.Fatalf("unknown extension PUT = %d, want 404", code)
	}

	// Missing skip field is 400.
	if code, _ := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/write-approval", phone, `{}`); code != 400 {
		t.Fatalf("missing skip PUT = %d, want 400", code)
	}

	// Read-only extension has no skip_write_approval field and rejects PUT with 400.
	if code, detail := call(t, mux, "GET", "/api/v1/extensions/readext/-/", phone, ""); code != 200 {
		t.Fatalf("GET readext = %d", code)
	} else if _, present := detail["skip_write_approval"]; present {
		t.Fatalf("readext must omit skip_write_approval, got %v", detail["skip_write_approval"])
	}
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/readext/-/write-approval", phone, `{"skip":true}`); code != 400 || out["code"] != "no_write_tools" {
		t.Fatalf("PUT readext = %d %v, want 400 no_write_tools", code, out)
	}

	// Outward-only extension also omits skip_write_approval and rejects PUT with 400.
	if code, detail := call(t, mux, "GET", "/api/v1/extensions/outonly/-/", phone, ""); code != 200 {
		t.Fatalf("GET outonly = %d", code)
	} else if _, present := detail["skip_write_approval"]; present {
		t.Fatalf("outonly must omit skip_write_approval, got %v", detail["skip_write_approval"])
	}
	if code, out := call(t, mux, "PUT", "/api/v1/extensions/outonly/-/write-approval", phone, `{"skip":true}`); code != 400 || out["code"] != "no_write_tools" {
		t.Fatalf("PUT outonly = %d %v, want 400 no_write_tools", code, out)
	}

	// Valid PUT persists across reload of ExtensionDetail and setting store.
	if code, detail := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/write-approval", phone, `{"skip":true}`); code != 200 || detail["skip_write_approval"] != true {
		t.Fatalf("PUT mcptest = %d %v", code, detail)
	}
	// Reset in-memory cache to verify store persistence.
	h.extensions.writeApprovals.mu.Lock()
	h.extensions.writeApprovals.loaded = false
	h.extensions.writeApprovals.settings = writeApprovalSettings{}
	h.extensions.writeApprovals.mu.Unlock()
	if code, detail := call(t, mux, "GET", "/api/v1/extensions/mcptest/-/", phone, ""); code != 200 || detail["skip_write_approval"] != true {
		t.Fatalf("GET mcptest after cache reset = %d skip_write_approval=%v, want true", code, detail["skip_write_approval"])
	}
}

func TestWriteApprovalClearedOnUninstall(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)
	waitLong(t, "mcptest_save offered", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})

	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)
	if code, detail := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/write-approval", phone, `{"skip":true}`); code != 200 || detail["skip_write_approval"] != true {
		t.Fatalf("PUT skip=true: %d %v", code, detail)
	}

	// Uninstall the extension.
	if err := h.extensions.reg.Uninstall(t.Context(), "mcptest", true, "owner"); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if p := h.extensions.reg.Get("mcptest"); p != nil {
		t.Fatalf("mcptest still registered after uninstall")
	}

	// Reinstall the same ID: must start with skip_write_approval == false and require a card.
	installMCPToolsExtension(t, h)
	waitLong(t, "mcptest_save re-offered", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})

	// Force re-read from store to confirm the setting was deleted durably, not only in memory.
	h.extensions.writeApprovals.mu.Lock()
	h.extensions.writeApprovals.loaded = false
	h.extensions.writeApprovals.settings = writeApprovalSettings{}
	h.extensions.writeApprovals.mu.Unlock()

	code, detail := call(t, mux, "GET", "/api/v1/extensions/mcptest/-/", phone, "")
	if code != 200 || detail["skip_write_approval"] != false {
		t.Fatalf("after reinstall GET detail: code=%d skip_write_approval=%v, want false", code, detail["skip_write_approval"])
	}
	if h.extensions.skipWriteApproval(t.Context(), h.extensions.reg.Snapshot("mcptest")) {
		t.Fatal("skipWriteApproval must be false after uninstall and reinstall")
	}
	prepared, _ := approveMCPWritePrepared(t, h, i18n.En)
	res, handled := h.CallTool(t.Context(), "server", "sess-reinstalled", "mcptest_save", json.RawMessage(`{"title":"after-reinstall"}`), true)
	if !handled || res.IsError {
		t.Fatalf("reinstalled write = handled:%v %+v", handled, res)
	}
	if *prepared != 1 {
		t.Fatalf("AskPrepared calls after reinstall = %d, want 1", *prepared)
	}
	// Ensure no stale key remains in store.
	var persisted writeApprovalSettings
	if _, err := h.store.Setting(t.Context(), extensionWriteApprovalKey, &persisted); err != nil {
		t.Fatalf("read setting: %v", err)
	}
	if persisted.Skip["mcptest"] {
		t.Fatalf("stale skip entry remained in store: %+v", persisted)
	}
	// Sanity check helper on nil/empty extension.
	if h.hasSkippableWriteTools(nil) || h.hasSkippableWriteTools(&extension.Extension{}) {
		t.Fatal("hasSkippableWriteTools(nil/empty) must be false")
	}
}
