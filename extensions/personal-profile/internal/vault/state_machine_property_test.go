package vault

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
)

type stateMachineCounts struct {
	steps                int
	commits              int
	emptyOptionalRejects int
	sensitivityCommits   int
	sensitivityRejects   int
	conflictRejects      int
	recordEdits          int
	recordCreates        int
	deletes              int
	copyPreferenceWrites int
	pinWrites            int
	customTypeWrites     int
	draftCommits         int
	issuingAuthorityMask int
	chatL3Refusals       int
	docTypeRedactions    int
	reloadChecks         int
}

func stateMachineReload(t *testing.T, st *store.Store, version uint64) {
	t.Helper()
	if _, err := NewService(st).loadAt(version); err != nil {
		t.Fatalf("snapshot at version %d does not load: %v", version, err)
	}
}

func stateMachineState(t *testing.T, st *store.Store) ([]byte, uint64) {
	t.Helper()
	payload, version, exists, err := st.Load()
	if err != nil || !exists {
		t.Fatalf("load: exists=%v err=%v", exists, err)
	}
	return payload, version
}

func TestVaultStateMachineProperty(t *testing.T) {
	const fixedKey = "abababababababababababababababababababababababababababababababab"
	fixedNow := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for seed := uint64(1); seed <= 16; seed++ {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			st, err := store.Open(t.TempDir(), fixedKey)
			if err != nil {
				t.Fatal(err)
			}
			svc := NewService(st)
			rng := rand.New(rand.NewPCG(seed, seed*7919+13))
			counts := stateMachineCounts{}
			var version uint64
			commit := func(next uint64, err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("seed %d setup: %v", seed, err)
				}
				if next != version+1 {
					t.Fatalf("seed %d setup version %d, want %d", seed, next, version+1)
				}
				version = next
				counts.commits++
			}
			commit(svc.Save(ActorOwnerUI, version, Change{Subject: &Subject{ID: "self", Kind: Person, Title: "Example"}}))
			commit(svc.Save(ActorOwnerUI, version, Change{Record: &Record{
				ID: "legacy_empty", SubjectID: "self", TemplateID: "identity", Title: "Legacy",
				Fields: map[string]string{"name": "Example", "gender": ""},
			}}))
			commit(svc.Save(ActorOwnerUI, version, Change{Record: &Record{
				ID: "doc", SubjectID: "self", TemplateID: "document", Title: "Doc",
				Fields: map[string]string{
					"doc_type": "张某某的护照", "holder_name": "张某某", "issuing_authority": "出入境管理局",
					"doc_number": "E12345678", "expiry_date": "2027-01-10",
				},
			}}))
			commit(svc.Save(ActorOwnerUI, version, Change{Record: &Record{
				ID: "phone_rec", SubjectID: "self", TemplateID: "contact", Title: "Phone",
				Fields: map[string]string{"phone": "13812345678", "purpose": "Work"},
			}}))
			commit(svc.Save(ActorOwnerUI, version, Change{Record: &Record{
				ID: "draft_rec", SubjectID: "self", TemplateID: "contact", Title: "Draft",
				Fields: map[string]string{"purpose": "Draft", "email": "draft@example.org"},
			}}))
			startVersion := version
			counts.commits = 0
			var createdIDs []string

			rejectUnchanged := func(before []byte, beforeVersion uint64, err error, want error) {
				t.Helper()
				if !errors.Is(err, want) {
					t.Fatalf("seed %d: got %v, want %v", seed, err, want)
				}
				after, afterVersion := stateMachineState(t, st)
				if afterVersion != beforeVersion || !bytes.Equal(before, after) {
					t.Fatalf("seed %d: rejected write changed the vault", seed)
				}
			}
			commitWrite := func(beforeVersion uint64, next uint64, err error) {
				t.Helper()
				if err != nil || next != beforeVersion+1 {
					t.Fatalf("seed %d: write at %d returned %d, %v", seed, beforeVersion, next, err)
				}
				version = next
				counts.commits++
				_, current := stateMachineState(t, st)
				if current != version {
					t.Fatalf("seed %d: stored version %d, want %d", seed, current, version)
				}
			}

			opOffset := rng.IntN(10)
			sensitivityToggle := 0
			for step := 0; step < 40; step++ {
				counts.steps++
				before, beforeVersion := stateMachineState(t, st)
				if beforeVersion != version {
					t.Fatalf("seed %d step %d: version drift %d != %d", seed, step, beforeVersion, version)
				}
				switch (opOffset + step) % 10 {
				case 0:
					level := Sensitivity(1 + rng.IntN(3))
					_, err := svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
						RecordID: "legacy_empty", FieldKey: "gender", Level: level, ConfirmedChatDisclosure: true,
					})
					rejectUnchanged(before, beforeVersion, err, ErrInvalid)
					counts.emptyOptionalRejects++
				case 1:
					if sensitivityToggle%2 == 0 {
						next, err := svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
							RecordID: "phone_rec", FieldKey: "phone", Level: L3,
						})
						commitWrite(version, next, err)
						counts.sensitivityCommits++
					} else {
						_, err := svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
							RecordID: "phone_rec", FieldKey: "phone", Level: L1,
						})
						rejectUnchanged(before, beforeVersion, err, ErrConfirmationRequired)
						counts.sensitivityRejects++
					}
					sensitivityToggle++
				case 2:
					target := []string{"phone_rec", "draft_rec"}[rng.IntN(2)]
					fields := map[string]string{"purpose": fmt.Sprintf("Edited %d", step)}
					if target == "draft_rec" && step%2 == 0 {
						fields["email"] = fmt.Sprintf("edit%d@example.org", step)
					}
					_, next, err := svc.EditRecord(ActorOwnerUI, version, RecordEdit{ID: target, Fields: fields})
					commitWrite(version, next, err)
					counts.recordEdits++
				case 3:
					_, err := svc.SetSensitivity(ActorOwnerUI, version-1, SensitivityChange{
						RecordID: "phone_rec", FieldKey: "purpose", Level: L2,
					})
					rejectUnchanged(before, beforeVersion, err, ErrConflict)
					counts.conflictRejects++
				case 4:
					template := []string{"contact", "address", "identity"}[rng.IntN(3)]
					fields := mustTemplate(t, template).Fields
					var keys []string
					for _, field := range fields {
						if rng.IntN(2) == 0 {
							keys = append(keys, field.Key)
						}
					}
					next, err := svc.SetCopyPreference(ActorOwnerUI, version, template, keys)
					commitWrite(version, next, err)
					counts.copyPreferenceWrites++
				case 5:
					next, _, err := svc.TogglePin(ActorOwnerUI, version, PinTarget{RecordID: "phone_rec"})
					commitWrite(version, next, err)
					counts.pinWrites++
				case 6:
					ct := CustomType{
						ID: fmt.Sprintf("ct_s%d_%d", seed, step), Name: fmt.Sprintf("Type %d", step),
						Fields: []CustomFieldSpec{{Key: "f_1", Label: "Field", Widget: WidgetText, DefaultSensitivity: L2}},
					}
					next, err := svc.SaveCustomType(ActorOwnerUI, version, ct)
					commitWrite(version, next, err)
					counts.customTypeWrites++
				case 7:
					draft, err := svc.PrepareDraft(Record{ID: "draft_rec", Fields: map[string]string{"purpose": fmt.Sprintf("Draft %d", step)}})
					if err != nil {
						t.Fatalf("seed %d: prepare draft: %v", seed, err)
					}
					receipt, err := svc.CommitDraft(draft.DraftID, version, fmt.Sprintf("req_%d_%d", seed, step))
					commitWrite(version, receipt.Version, err)
					counts.draftCommits++
				case 8:
					id := fmt.Sprintf("rec_s%d_%d", seed, step)
					next, err := svc.SaveRecord(ActorOwnerUI, version, Record{
						ID: id, TemplateID: "contact",
						Fields: map[string]string{"purpose": fmt.Sprintf("Created %d", step), "email": fmt.Sprintf("u%d@example.org", step)},
					}, "Myself")
					commitWrite(version, next, err)
					createdIDs = append(createdIDs, id)
					counts.recordCreates++
				case 9:
					if len(createdIDs) > 0 {
						id := createdIDs[0]
						createdIDs = createdIDs[1:]
						next, err := svc.Delete(ActorOwnerUI, version, DeleteTarget{RecordID: id})
						commitWrite(version, next, err)
						counts.deletes++
					}
				}

				projected, err := svc.Project(Selection{RecordID: "doc", Fields: []string{"issuing_authority"}}, View{Channel: ChannelChat})
				if err != nil || projected.Sensitivity != L2 || !strings.Contains(projected.Summary, "****") || strings.Contains(projected.Summary, "出入境管理局") {
					t.Fatalf("seed %d step %d: issuing authority summary %+v, %v", seed, step, projected, err)
				}
				counts.issuingAuthorityMask++
				if _, err := svc.Project(Selection{RecordID: "doc", Fields: []string{"doc_number"}}, View{Channel: ChannelChat}); !errors.Is(err, ErrForbidden) {
					t.Fatalf("seed %d step %d: L3 chat selection err=%v", seed, step, err)
				}
				counts.chatL3Refusals++
				alerts, err := svc.ExpiryAlerts(fixedNow, 365)
				if err != nil {
					t.Fatalf("seed %d step %d: expiry alerts: %v", seed, step, err)
				}
				found := false
				for _, alert := range alerts {
					if alert.RecordID == "doc" {
						found = true
						if alert.DocType != "" || strings.Contains(alert.DocType, "张某某") {
							t.Fatalf("seed %d step %d: doc type leaked: %+v", seed, step, alert)
						}
					}
				}
				if !found {
					t.Fatalf("seed %d step %d: document expiry alert missing", seed, step)
				}
				counts.docTypeRedactions++
				stateMachineReload(t, st, version)
				counts.reloadChecks++
			}

			if counts.steps != 40 || counts.reloadChecks != 40 {
				t.Fatalf("seed %d insufficient step coverage: %+v", seed, counts)
			}
			if counts.emptyOptionalRejects < 4 || counts.conflictRejects < 4 || counts.sensitivityRejects < 2 {
				t.Fatalf("seed %d insufficient rejection coverage: %+v", seed, counts)
			}
			if counts.sensitivityCommits < 2 || counts.recordEdits < 4 || counts.recordCreates < 4 || counts.copyPreferenceWrites < 4 || counts.pinWrites < 4 || counts.customTypeWrites < 4 || counts.draftCommits < 4 {
				t.Fatalf("seed %d insufficient write coverage: %+v", seed, counts)
			}
			if counts.deletes < 1 {
				t.Fatalf("seed %d insufficient delete coverage: %+v", seed, counts)
			}
			if counts.issuingAuthorityMask != 40 || counts.chatL3Refusals != 40 || counts.docTypeRedactions != 40 {
				t.Fatalf("seed %d insufficient privacy assertion coverage: %+v", seed, counts)
			}
			if version != startVersion+uint64(counts.commits) {
				t.Fatalf("seed %d version %d, want start %d + %d commits", seed, version, startVersion, counts.commits)
			}
		})
	}
}

func mustTemplate(t *testing.T, id string) Template {
	t.Helper()
	template, ok := lookupTemplate(id, nil)
	if !ok {
		t.Fatalf("missing template %s", id)
	}
	return template
}
