package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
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
