package main

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
)

func TestLookupMasksIssuingAuthorityAndExpiryDocType(test *testing.T) {
	dir := test.TempDir()
	owner, version := seedLookup(test, dir, testVaultKey)
	version, err := owner.Save(vault.ActorOwnerUI, version, vault.Change{Record: &vault.Record{
		ID: "doc_iso", SubjectID: "self", TemplateID: "document", Title: "Passport",
		Fields: map[string]string{
			"doc_type": "张某某的护照", "holder_name": "张某某", "issuing_authority": "出入境管理局",
			"doc_number": "E12345678", "expiry_date": time.Now().AddDate(0, 0, 10).Format(time.DateOnly),
		},
	}})
	if err != nil {
		test.Fatal(err)
	}
	host := lookupHost(test, dir, testVaultKey)
	summary := lookupCall(test, host, `{"record_id":"doc_iso","fields":["issuing_authority"]}`, "")
	if !strings.Contains(summary, "L2") || strings.Contains(summary, "出入境管理局") {
		test.Fatalf("L2 issuing authority lookup leaked plaintext: %q", summary)
	}
	alerts := lookupCall(test, host, `{"expiring_within_days":30}`, "")
	if !strings.Contains(alerts, `"record_id":"doc_iso"`) || strings.Contains(alerts, "张某某") || strings.Contains(alerts, "E12345678") {
		test.Fatalf("expiry lookup leaked doc_type or protected fields: %q", alerts)
	}
	version, err = owner.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{
		RecordID: "doc_iso", FieldKey: "issuing_authority", Level: vault.L1, ConfirmedChatDisclosure: true,
	})
	if err != nil {
		test.Fatal(err)
	}
	if got := lookupCall(test, host, `{"record_id":"doc_iso","fields":["issuing_authority"]}`, ""); got != "出入境管理局" {
		test.Fatalf("confirmed L1 issuing authority lookup: %q", got)
	}
}

func TestPlaintextMCPToolBlocksReplayEndToEnd(t *testing.T) {
	dir := t.TempDir()
	owner, version := seedCard(t, dir)
	host := lookupHost(t, dir, testVaultKey)

	const args = `{"record_id":"contact","fields":["phone"]}`
	got := draftRPC(t, host, "do", plaintextTool, args, "mt_once_1", "")
	if got != "13812345678" {
		t.Fatalf("first plaintext reveal = %q, want 13812345678", got)
	}
	if _, _, err := owner.EditRecord(vault.ActorOwnerUI, version, vault.RecordEdit{
		ID:     "contact",
		Fields: map[string]string{"phone": "13987654321"},
	}); err != nil {
		t.Fatal(err)
	}
	draftRPC(t, host, "do", plaintextTool, args, "mt_once_1", "replay")

	const workers = 8
	start := make(chan struct{})
	codes := make(chan string, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var res struct{ Text string }
			err := host.Call("mcp_tools.do", map[string]any{
				"contribution": plaintextTool,
				"request_id":   "mt_once_concurrent",
				"args":         json.RawMessage(args),
			}, &res)
			if err == nil {
				if res.Text != "13987654321" {
					codes <- "bad_text:" + res.Text
					return
				}
				codes <- "ok"
				return
			}
			var rpc *ext.Error
			if errors.As(err, &rpc) {
				codes <- rpc.Code
				return
			}
			codes <- "unexpected:" + err.Error()
		}()
	}
	close(start)
	wg.Wait()
	close(codes)

	okCount, replayCount := 0, 0
	for c := range codes {
		switch c {
		case "ok":
			okCount++
		case "replay":
			replayCount++
		default:
			t.Fatalf("unexpected concurrent plaintext RPC outcome: %s", c)
		}
	}
	if okCount != 1 || replayCount != workers-1 {
		t.Fatalf("concurrent plaintext MCP ok=%d replay=%d, want 1/%d", okCount, replayCount, workers-1)
	}
}
