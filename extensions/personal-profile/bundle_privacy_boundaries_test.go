package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestBundleOverviewMyCardHidesSensitiveContactMasks(t *testing.T) {
	app := testBundle(t, func(svc *vault.Service) {
		v, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{Name: "Example", Phone: "13812345678", Email: "secret@example.org"})
		if err != nil {
			t.Fatal(err)
		}
		card, err := svc.MyCard()
		if err != nil {
			t.Fatal(err)
		}
		for _, change := range []vault.SensitivityChange{
			{RecordID: card.ContactID, FieldKey: "phone", Level: vault.L3},
			{RecordID: card.ContactID, FieldKey: "email", Level: vault.L3},
		} {
			v, err = svc.SetSensitivity(vault.ActorOwnerUI, v, change)
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	raw := queryData(t, app, "overview", "{}")
	var overview bundleOverview
	if err := json.Unmarshal([]byte(raw), &overview); err != nil || overview.MyCard == nil {
		t.Fatalf("overview decode: %v", err)
	}
	byKey := map[string]bundleField{}
	for _, field := range overview.MyCard.Fields {
		byKey[field.Key] = field
	}
	if byKey["phone"].Display != "****" || byKey["email"].Display != "****" {
		t.Fatalf("L3 contact fields not fully masked: %+v", byKey)
	}
	cardJSON, err := json.Marshal(overview.MyCard)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"13812345678", "138****5678", "secret@example.org", "s***@example.org"} {
		if strings.Contains(string(cardJSON), secret) {
			t.Fatalf("My Card overview leaked sensitive contact mask %q: %s", secret, cardJSON)
		}
	}
}

func TestL3PhoneMasksHiddenAcrossBundleOverviewRecordAndDeclarativeUI(t *testing.T) {
	seed := func(svc *vault.Service) {
		v, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{
			Name:  "Example User",
			Phone: "13812345678",
			Email: "secret@example.org",
		})
		if err != nil {
			t.Fatal(err)
		}
		card, err := svc.MyCard()
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range []vault.SensitivityChange{
			{RecordID: card.ContactID, FieldKey: "phone", Level: vault.L3},
			{RecordID: card.ContactID, FieldKey: "email", Level: vault.L3},
		} {
			v, err = svc.SetSensitivity(vault.ActorOwnerUI, v, ch)
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	app := testBundle(t, seed)
	overviewRaw := queryData(t, app, "overview", "{}")
	for _, secret := range []string{"13812345678", "138****5678", "secret@example.org", "s***@example.org"} {
		if strings.Contains(overviewRaw, secret) {
			t.Fatalf("bundle overview leaked L3 contact mask %q: %s", secret, overviewRaw)
		}
	}
	var overview bundleOverview
	if err := json.Unmarshal([]byte(overviewRaw), &overview); err != nil || overview.MyCard == nil {
		t.Fatalf("overview decode: %v", err)
	}
	recordRaw := queryData(t, app, "record", fmt.Sprintf(`{"id":%q}`, overview.MyCard.ContactID))
	for _, secret := range []string{"13812345678", "138****5678", "secret@example.org", "s***@example.org"} {
		if strings.Contains(recordRaw, secret) {
			t.Fatalf("bundle record detail leaked L3 contact mask %q: %s", secret, recordRaw)
		}
	}

	h := startVaultHost(t, "en", seed)
	home := h.render()
	assertValidView(t, home, "13812345678", "138****5678", "secret@example.org", "s***@example.org")
}

func TestL3PhoneMasksHiddenAcrossDeclarativeDetailCopySensitivityAndProfile(t *testing.T) {
	var contactID string
	seed := func(svc *vault.Service) {
		v, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{
			Name:  "Example User",
			Phone: "13812345678",
			Email: "secret@example.org",
		})
		if err != nil {
			t.Fatal(err)
		}
		card, err := svc.MyCard()
		if err != nil {
			t.Fatal(err)
		}
		contactID = card.ContactID
		for _, ch := range []vault.SensitivityChange{
			{RecordID: card.ContactID, FieldKey: "phone", Level: vault.L3},
			{RecordID: card.ContactID, FieldKey: "email", Level: vault.L3},
		} {
			v, err = svc.SetSensitivity(vault.ActorOwnerUI, v, ch)
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := svc.Save(vault.ActorOwnerUI, v, vault.Change{Profile: &vault.Profile{
			ID: "prof_l3_phone", Title: "Contact Bundle",
			Slots: map[string]vault.Binding{
				"phone": {RecordID: card.ContactID, FieldKey: "phone"},
			},
		}}); err != nil {
			t.Fatal(err)
		}
	}

	h := startVaultHost(t, "en", seed)
	h.render()

	// Check both untrusted device and trusted unrevealed device across UIVersion 17 and 18.
	for _, tc := range []struct {
		name      string
		device    wire.ViewerDeviceID
		uiVersion int
	}{
		{"trusted_v17_masked", testDeviceID, 17},
		{"untrusted_v17_masked", "", 17},
		{"untrusted_v18_masked", "", 18},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renderScreen := func(st pageState) *wire.View {
				var v wire.View
				if err := h.host.Call("ui.render", wire.UIParams{
					Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
					UIVersion: tc.uiVersion, Locale: "en", ViewerDeviceID: tc.device,
					State: ext.EncodeState(st),
				}, &v); err != nil {
					t.Fatal(err)
				}
				return &v
			}
			for _, st := range []pageState{
				{Screen: screenRecord, ID: contactID},
				{Screen: screenSensitivity, ID: contactID},
				{Screen: screenProfile, ID: "prof_l3_phone"},
			} {
				v := renderScreen(st)
				assertValidView(t, v, "13812345678", "138****5678", "secret@example.org", "s***@example.org")
			}
		})
	}

	// On trusted v18 unrevealed, visible row values still hide L3 phone mask (while native copy holds plaintext).
	var v18 wire.View
	if err := h.host.Call("ui.render", wire.UIParams{
		Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
		UIVersion: 18, Locale: "en", ViewerDeviceID: testDeviceID,
		State: ext.EncodeState(pageState{Screen: screenRecord, ID: contactID}),
	}, &v18); err != nil {
		t.Fatal(err)
	}
	assertValidView(t, &v18)
	row := findComponent(&v18, "rfield-phone")
	if row == nil || row.Value != "****" {
		t.Fatalf("v18 unrevealed L3 phone row value = %+v, want ****", row)
	}

	// Explicit reveal on trusted device still works.
	var revealed wire.View
	if err := h.host.Call("ui.render", wire.UIParams{
		Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
		UIVersion: 17, Locale: "en", ViewerDeviceID: testDeviceID,
		State: ext.EncodeState(pageState{Screen: screenRecord, ID: contactID, Reveal: true}),
	}, &revealed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(assertValidView(t, &revealed), "13812345678") {
		t.Fatal("trusted explicit reveal lost L3 phone plaintext")
	}
}

func TestBundleCopyPreferenceNullFieldsResetsDefault(t *testing.T) {
	app := testBundle(t, seedSampleVault(t))
	start := propertyOverview(t, app).Version
	mustAction(t, app, "save_copy_preference", fmt.Sprintf(`{"version":%d,"template_id":"address","fields":["recipient","phone"]}`, start))
	o := propertyOverview(t, app)
	if o.Version != start+1 || len(o.CopyPreferences["address"]) != 2 {
		t.Fatalf("copy preference not saved: %+v", o.CopyPreferences)
	}
	mustAction(t, app, "save_copy_preference", fmt.Sprintf(`{"version":%d,"template_id":"address","fields":null}`, o.Version))
	o = propertyOverview(t, app)
	if o.Version != start+2 {
		t.Fatalf("null fields reset did not commit: version %d", o.Version)
	}
	if _, exists := o.CopyPreferences["address"]; exists {
		t.Fatalf("null fields did not reset preference: %+v", o.CopyPreferences)
	}
	rejectAction(t, app, "save_copy_preference", fmt.Sprintf(`{"version":%d,"template_id":"address"}`, o.Version), "invalid")
}

func TestBundleOverviewExpiryAlertTitlesFollowLocale(t *testing.T) {
	app := testBundle(t, func(svc *vault.Service) {
		v, err := svc.Save(vault.ActorOwnerUI, 0, vault.Change{Subject: &vault.Subject{ID: "subj_self", Kind: vault.Person, Title: "Sample"}})
		if err != nil {
			t.Fatal(err)
		}
		v, err = svc.Save(vault.ActorOwnerUI, v, vault.Change{Record: &vault.Record{
			ID: "car", TemplateID: "vehicle", SubjectID: "subj_self", Title: "My Car",
			Fields: map[string]string{"model": "Civic", "inspection_expiry": "2026-06-20"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Save(vault.ActorOwnerUI, v, vault.Change{Record: &vault.Record{
			ID: "doc", TemplateID: "document", SubjectID: "subj_self", Title: "My Doc",
			Fields: map[string]string{"doc_number": "E12345678", "expiry_date": "2026-06-20"},
		}}); err != nil {
			t.Fatal(err)
		}
	})
	app.now = func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		locale   string
		carTitle string
		docTitle string
		forbid   string
	}{
		{"en", "Inspection Expiry", "Document expiry", "年检到期日"},
		{"zh-Hans", "年检到期日", "证件到期", "Inspection Expiry"},
	} {
		res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{
			Query: "overview", Params: json.RawMessage(`{}`), Locale: tc.locale, ViewerDeviceID: testDeviceID,
		}})
		if err != nil {
			t.Fatalf("%s: %v", tc.locale, err)
		}
		var overview bundleOverview
		if err := json.Unmarshal(res.Data, &overview); err != nil || len(overview.ExpiryAlerts) != 2 {
			t.Fatalf("%s: alerts %+v (%v)", tc.locale, overview.ExpiryAlerts, err)
		}
		titles := map[string]string{}
		for _, alert := range overview.ExpiryAlerts {
			titles[alert.RecordID] = alert.Title
		}
		if titles["car"] != tc.carTitle || titles["doc"] != tc.docTitle || strings.Contains(string(res.Data), tc.forbid) {
			t.Fatalf("%s: alert titles %+v in %s", tc.locale, titles, res.Data)
		}
	}
}
