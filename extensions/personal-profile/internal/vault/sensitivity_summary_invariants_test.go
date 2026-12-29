package vault

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSetSensitivityRejectsOverrideOnEmptyOptionalField(t *testing.T) {
	service, store, version := populated(t)
	record := Record{ID: "legacy_empty_gender", SubjectID: "self", Title: "Legacy", TemplateID: "identity",
		Fields: map[string]string{"name": "Example", "gender": ""}}
	version = save(t, service, version, Change{Record: &record})
	before := bytes.Clone(store.payload)
	if _, err := service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
		RecordID: record.ID, FieldKey: "gender", Level: L2,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sensitivity override on empty optional field was accepted: %v", err)
	}
	if store.version != version || !bytes.Equal(store.payload, before) {
		t.Fatal("rejected sensitivity change modified the stored snapshot")
	}
	reloaded, err := NewService(store).loadAt(version)
	if err != nil || len(reloaded.Records) == 0 {
		t.Fatalf("vault no longer loads after rejected change: %v", err)
	}
	version, err = service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
		RecordID: record.ID, FieldKey: "name", Level: L3,
	})
	if err != nil {
		t.Fatalf("populated field sensitivity change failed: %v", err)
	}
	if _, err := NewService(store).loadAt(version); err != nil {
		t.Fatalf("vault does not load after committed sensitivity change: %v", err)
	}
}

func TestIssuingAuthorityRequiresL1ForSummaryDisclosure(t *testing.T) {
	service, _, version := populated(t)
	record := Record{ID: "doc_issuer", SubjectID: "self", TemplateID: "document", Title: "Doc",
		Fields: map[string]string{
			"doc_type": "护照", "holder_name": "示例人", "doc_number": "E12345678", "issuing_authority": "出入境管理局",
		}}
	version = save(t, service, version, Change{Record: &record})
	projected, err := service.Project(Selection{RecordID: record.ID, Fields: []string{"issuing_authority"}}, View{Channel: ChannelChat})
	if err != nil || projected.Sensitivity != L2 || projected.Summary != "签发机关/国家：****" || strings.Contains(projected.Summary, "出入境管理局") {
		t.Fatalf("default L2 issuing authority summary: %+v, %v", projected, err)
	}
	version, err = service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
		RecordID: record.ID, FieldKey: "issuing_authority", Level: L1, ConfirmedChatDisclosure: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	projected, err = service.Project(Selection{RecordID: record.ID, Fields: []string{"issuing_authority", "holder_name"}}, View{Channel: ChannelChat})
	if err != nil || !strings.Contains(projected.Summary, "出入境管理局") || strings.Contains(projected.Summary, "示例人") {
		t.Fatalf("L1 issuing authority summary: %+v, %v", projected, err)
	}
}

func TestExpiryDocTypeHidesNonPublicFieldValues(t *testing.T) {
	service, _, version := populated(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for id, fields := range map[string]map[string]string{
		"holder": {"doc_type": "示例人护照", "holder_name": "示例人", "doc_number": "E12345678", "expiry_date": "2027-01-10"},
		"issuer": {"doc_type": "出入境管理局证件", "issuing_authority": "出入境管理局", "doc_number": "E12345678", "expiry_date": "2027-01-10"},
		"public": {"doc_type": "护照", "doc_number": "E12345678", "expiry_date": "2027-01-10"},
	} {
		version = save(t, service, version, Change{Record: &Record{ID: id, SubjectID: "self", TemplateID: "document", Title: "Doc", Fields: fields}})
	}
	alerts, err := service.ExpiryAlerts(now, 30)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]ExpiryAlert{}
	for _, alert := range alerts {
		byID[alert.RecordID] = alert
	}
	if byID["holder"].DocType != "" || byID["issuer"].DocType != "" || byID["public"].DocType != "护照" {
		t.Fatalf("unexpected doc types: %+v", byID)
	}
	version, err = service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
		RecordID: "holder", FieldKey: "holder_name", Level: L1, ConfirmedChatDisclosure: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	alerts, err = service.ExpiryAlerts(now, 30)
	if err != nil {
		t.Fatal(err)
	}
	for _, alert := range alerts {
		if alert.RecordID == "holder" && alert.DocType != "示例人护照" {
			t.Fatalf("confirmed L1 holder name still redacted: %+v", alert)
		}
	}
}

func TestExpiryDocTypeRedactsCaseInsensitiveProtectedValues(t *testing.T) {
	service, _, version := populated(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for id, fields := range map[string]map[string]string{
		"doc_num_case": {"doc_type": "e12345678 passport", "doc_number": "E12345678", "expiry_date": "2027-01-10"},
		"holder_case":  {"doc_type": "alex chen passport", "holder_name": "Alex Chen", "doc_number": "P99887766", "expiry_date": "2027-01-10"},
		"short_safe":   {"doc_type": "Passport", "holder_name": "A", "doc_number": "P11223344", "expiry_date": "2027-01-10"},
	} {
		version = save(t, service, version, Change{Record: &Record{ID: id, SubjectID: "self", TemplateID: "document", Title: "Doc", Fields: fields}})
	}
	alerts, err := service.ExpiryAlerts(now, 30)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]ExpiryAlert{}
	for _, alert := range alerts {
		byID[alert.RecordID] = alert
	}
	if byID["doc_num_case"].DocType != "" {
		t.Fatalf("case-folded L3 doc_number leaked in DocType: %+v", byID["doc_num_case"])
	}
	if byID["holder_case"].DocType != "" {
		t.Fatalf("case-folded L2 holder_name leaked in DocType: %+v", byID["holder_case"])
	}
	if byID["short_safe"].DocType != "Passport" {
		t.Fatalf("short 1-rune holder_name falsely redacted DocType: %+v", byID["short_safe"])
	}
}

func TestSaveCustomTypeBoundsFieldKeysAndOptions(t *testing.T) {
	service, store, version := populated(t)
	before := bytes.Clone(store.payload)
	for _, edit := range []func(*CustomType){
		func(ct *CustomType) { ct.Fields[0].Key = strings.Repeat("k", 41) },
		func(ct *CustomType) {
			ct.Fields[0].Widget = WidgetSelect
			ct.Fields[0].Options = []string{strings.Repeat("选", 2001)}
		},
	} {
		ct := warrantyType()
		ct.ID = "ct_bounds"
		edit(&ct)
		if _, err := service.SaveCustomType(ActorOwnerUI, version, ct); !errors.Is(err, ErrInvalid) {
			t.Fatalf("out-of-view custom type accepted: %v", err)
		}
	}
	if store.version != version || !bytes.Equal(store.payload, before) {
		t.Fatal("rejected custom type changed the vault")
	}
	longKey := strings.Repeat("k", 41)
	legacyType := CustomType{ID: "ct_legacy_key", Name: "Legacy", Fields: []CustomFieldSpec{
		{Key: longKey, Label: "Field", Widget: WidgetText, DefaultSensitivity: L2},
	}}
	legacy := &memoryStore{payload: []byte(`{"schema":1,"subjects":{},"records":{},"profiles":{},"custom_types":{` +
		`"ct_legacy_key":{"id":"ct_legacy_key","name":"Legacy","fields":[{"key":"` + longKey + `","label":"Field","widget":"text","default_sensitivity":2}]}}}`)}
	if state, err := NewService(legacy).loadAt(0); err != nil || len(state.CustomTypes) != 1 {
		t.Fatalf("legacy long-key custom type did not load: %v", err)
	}
	legacyType.Name = "Legacy Renamed"
	if _, err := NewService(legacy).SaveCustomType(ActorOwnerUI, 0, legacyType); err != nil {
		t.Fatalf("legacy long-key custom type could not be edited: %v", err)
	}
	ct := warrantyType()
	ct.ID = "ct_short_key"
	ct.Fields[0].Key = strings.Repeat("k", 40)
	ct.Fields[6].Options = []string{strings.Repeat("选", 2000)}
	if _, err := service.SaveCustomType(ActorOwnerUI, version, ct); err != nil {
		t.Fatalf("valid custom type rejected: %v", err)
	}
}
