package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
)

func TestDeclarativeCreatePrefillSkipsSensitiveMyCardFields(t *testing.T) {
	seedCard := func(raiseName, raisePhone bool) func(*vault.Service) {
		return func(svc *vault.Service) {
			v, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{Name: "Secret Name", Phone: "13812345678"})
			if err != nil {
				t.Fatal(err)
			}
			card, err := svc.MyCard()
			if err != nil {
				t.Fatal(err)
			}
			if raiseName {
				if v, err = svc.SetSensitivity(vault.ActorOwnerUI, v, vault.SensitivityChange{RecordID: card.IdentityID, FieldKey: "name", Level: vault.L3}); err != nil {
					t.Fatal(err)
				}
			}
			if raisePhone {
				if _, err = svc.SetSensitivity(vault.ActorOwnerUI, v, vault.SensitivityChange{RecordID: card.ContactID, FieldKey: "phone", Level: vault.L3}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	t.Run("sensitive name skipped public phone kept", func(t *testing.T) {
		h := startVaultHost(t, "en", seedCard(true, false))
		h.render()
		_, form := h.act("nav:record_new:address", nil)
		if field := findField(form, "f_recipient"); field == nil || field.Value != "" {
			t.Fatalf("sensitive My Card name prefilled: %+v", field)
		}
		if field := findField(form, "f_phone"); field == nil || field.Value != "13812345678" {
			t.Fatalf("public My Card phone missing from prefill: %+v", field)
		}
		body, err := json.Marshal(form)
		if err != nil || strings.Contains(string(body), "Secret Name") {
			t.Fatalf("address form leaked sensitive My Card name: %s (%v)", body, err)
		}
		_, bankForm := h.act("nav:record_new:bank_card", nil)
		if field := findField(bankForm, "f_holder_name"); field == nil || field.Value != "" {
			t.Fatalf("sensitive My Card name prefilled into bank card: %+v", field)
		}
	})
	t.Run("sensitive phone skipped", func(t *testing.T) {
		h := startVaultHost(t, "en", seedCard(false, true))
		h.render()
		_, form := h.act("nav:record_new:address", nil)
		if field := findField(form, "f_phone"); field == nil || field.Value != "" {
			t.Fatalf("sensitive My Card phone prefilled: %+v", field)
		}
		body, err := json.Marshal(form)
		if err != nil || strings.Contains(string(body), "13812345678") {
			t.Fatalf("address form leaked sensitive My Card phone: %s (%v)", body, err)
		}
	})
}

func TestDeclarativeRecordEditKeepsAutomaticTitlesRefreshing(t *testing.T) {
	t.Run("contact auto title follows phone edit", func(t *testing.T) {
		h := startVaultHost(t, "en", nil)
		h.render()
		h.act("nav:record_new:contact", nil)
		_, created := h.act("save_record", map[string]string{"f_phone": "13812345678"})
		var state pageState
		if err := json.Unmarshal([]byte(created.State), &state); err != nil {
			t.Fatal(err)
		}
		header := findComponent(created, "record-header")
		if header == nil || header.Title != "138****5678" {
			t.Fatalf("missing derived contact title: %+v", header)
		}
		_, edit := h.act("nav:record_edit:"+state.ID, nil)
		title := findField(edit, "title")
		if title == nil || title.Value != "" {
			t.Fatalf("automatic title prefilled as explicit value: %+v", title)
		}
		_, saved := h.act("save_record", map[string]string{"f_phone": "13912349999", "title": ""})
		updated := findComponent(saved, "record-header")
		if updated == nil || updated.Title != "139****9999" {
			t.Fatalf("automatic title did not refresh: %+v", updated)
		}
		body, _ := json.Marshal(saved)
		if strings.Contains(string(body), "138****5678") {
			t.Fatalf("stale automatic title remained after edit: %s", body)
		}
	})
	t.Run("identity automatic title does not freeze private name", func(t *testing.T) {
		h := startVaultHost(t, "en", func(svc *vault.Service) {
			v, err := svc.Save(vault.ActorOwnerUI, 0, vault.Change{Subject: &vault.Subject{ID: "subj_self", Kind: vault.Person, Title: "Sample"}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Save(vault.ActorOwnerUI, v, vault.Change{Record: &vault.Record{
				ID: "rec_identity", TemplateID: "identity", SubjectID: "subj_self",
				Fields: map[string]string{"name": "张小明", "gender": "male"},
			}}); err != nil {
				t.Fatal(err)
			}
		})
		h.render()
		_, edit := h.act("nav:record_edit:rec_identity", nil)
		if title := findField(edit, "title"); title == nil || title.Value != "" {
			t.Fatalf("automatic identity title prefilled as explicit value: %+v", title)
		}
		_, saved := h.act("save_record", map[string]string{"f_name": "张小明", "f_gender": "male", "title": ""})
		header := findComponent(saved, "record-header")
		if header == nil || header.Title != "身份信息" {
			t.Fatalf("private name frozen into explicit title: %+v", header)
		}
		assertValidView(t, saved, "张小明")
	})
}

func TestDeclarativeSubjectEditBoundsLongTitle(t *testing.T) {
	longTitle := strings.Repeat("S", 2500)
	h := startVaultHost(t, "en", func(svc *vault.Service) {
		if _, err := svc.Save(vault.ActorOwnerUI, 0, vault.Change{Subject: &vault.Subject{
			ID: "subj_long", Kind: vault.Person, Title: longTitle,
		}}); err != nil {
			t.Fatal(err)
		}
	})
	h.render()
	_, view := h.act("nav:subject_edit:subj_long", nil)
	if findSection(view, "subject-edit-too-long") == nil {
		t.Fatal("long subject title did not render the non-destructive edit notice")
	}
	body, _ := json.Marshal(view)
	if strings.Contains(string(body), longTitle) {
		t.Fatal("long subject title was rendered in a field")
	}
}

func TestDeclarativeExpiryAlertTitlesFollowLocale(t *testing.T) {
	for _, tc := range []struct {
		locale string
		want   string
		forbid string
	}{
		{"en", "Inspection Expiry", "年检到期日"},
		{"zh-Hans", "年检到期日", "Inspection Expiry"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			app := newVaultApp()
			app.now = func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }
			h := startVaultHostWithApp(t, app, tc.locale, testVaultKey, func(svc *vault.Service) {
				v, err := svc.SaveMyCard(vault.ActorOwnerUI, 0, vault.MyCard{Name: "Sample", Gender: "male"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := svc.Save(vault.ActorOwnerUI, v, vault.Change{Record: &vault.Record{
					ID: "car", TemplateID: "vehicle", SubjectID: "subj_self", Title: "My Car",
					Fields: map[string]string{"model": "Civic", "inspection_expiry": "2026-06-20"},
				}}); err != nil {
					t.Fatal(err)
				}
			})
			home := h.render()
			body, err := json.Marshal(home)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), tc.want) || strings.Contains(string(body), tc.forbid) {
				t.Fatalf("expiry alert title not localized for %s: %s", tc.locale, body)
			}
		})
	}
}
