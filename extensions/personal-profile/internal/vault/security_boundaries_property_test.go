package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"pgregory.net/rapid"
)

func TestProjectOneTimePreventsSequentialAndConcurrentReplay(t *testing.T) {
	svc, _, version := populated(t)
	sel := Selection{RecordID: "phone", Fields: []string{"phone"}}

	// Rejected requests (invalid selection or L3 secret) must not consume requestID.
	if _, err := svc.ProjectOneTime(Selection{ProfileID: "delivery", RecipeID: "delivery_full"}, "req_reusable"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("profile one-time reveal err = %v, want ErrInvalid", err)
	}
	version, err := svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: "phone", FieldKey: "phone", Level: L3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ProjectOneTime(sel, "req_reusable"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("L3 one-time reveal err = %v, want ErrForbidden", err)
	}
	version, err = svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: "phone", FieldKey: "phone", Level: L2})
	if err != nil {
		t.Fatal(err)
	}

	// First legitimate consumption succeeds once.
	proj, err := svc.ProjectOneTime(sel, "req_reusable")
	if err != nil || proj.Text != "00012345678" {
		t.Fatalf("first ProjectOneTime = (%+v, %v), want plaintext", proj, err)
	}
	// Mutating the record and replaying the same requestID must fail with ErrReplay.
	_, version, err = svc.EditRecord(ActorOwnerUI, version, RecordEdit{
		ID:     "phone",
		Fields: map[string]string{"phone": "13999998888"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.ProjectOneTime(sel, "req_reusable"); !errors.Is(err, ErrReplay) || got != (Projection{}) {
		t.Fatalf("replayed ProjectOneTime = (%+v, %v), want ErrReplay", got, err)
	}

	// Concurrent calls sharing one requestID must yield exactly one plaintext release.
	const workers = 16
	start := make(chan struct{})
	results := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := svc.ProjectOneTime(sel, "req_concurrent")
			if err == nil && got.Text != "13999998888" {
				results <- fmt.Errorf("unexpected text %q", got.Text)
				return
			}
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	wins, replays := 0, 0
	for err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrReplay):
			replays++
		default:
			t.Fatalf("unexpected concurrent ProjectOneTime error: %v", err)
		}
	}
	if wins != 1 || replays != workers-1 {
		t.Fatalf("concurrent ProjectOneTime wins=%d replays=%d, want 1/%d", wins, replays, workers-1)
	}

	// Verify bounded FIFO retention caps in-memory request tracking.
	for i := range maxPlaintextRequests + 32 {
		if _, err := svc.ProjectOneTime(sel, fmt.Sprintf("req_bound_%d", i)); err != nil {
			t.Fatalf("bounded request %d failed: %v", i, err)
		}
	}
	svc.ledger.mu.Lock()
	gotLen := len(svc.ledger.plaintextReqs)
	gotOrder := len(svc.ledger.plaintextOrder)
	svc.ledger.mu.Unlock()
	if gotLen != maxPlaintextRequests || gotOrder != maxPlaintextRequests {
		t.Fatalf("plaintext request map size = (%d, %d), want %d", gotLen, gotOrder, maxPlaintextRequests)
	}
	if _, err := svc.ProjectOneTime(sel, fmt.Sprintf("req_bound_%d", maxPlaintextRequests+31)); !errors.Is(err, ErrReplay) {
		t.Fatalf("most recent requestID was not retained: %v", err)
	}
}

func TestDescribeOneTimeRevealAtomicSnapshotAndValidation(t *testing.T) {
	svc, _, version := populated(t)
	if _, err := svc.DescribeOneTimeReveal(Selection{ProfileID: "delivery", RecipeID: "delivery_full"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("profile describe = %v, want ErrInvalid", err)
	}
	info, err := svc.DescribeOneTimeReveal(Selection{RecordID: "phone", Fields: []string{"phone"}})
	if err != nil {
		t.Fatalf("DescribeOneTimeReveal: %v", err)
	}
	if info.Projection.Text != "00012345678" || info.Record.ID != "phone" {
		t.Fatalf("unexpected reveal info: %+v", info)
	}
	for _, f := range info.Record.Fields {
		if f.PlainValue != "" {
			t.Fatalf("masked RecordInfo leaked PlainValue: %+v", f)
		}
	}
	if _, err := svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: "phone", FieldKey: "phone", Level: L3}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DescribeOneTimeReveal(Selection{RecordID: "phone", Fields: []string{"phone"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("L3 DescribeOneTimeReveal = %v, want ErrForbidden", err)
	}
}

func TestPrepareDraftBoundedQueueAndClear(t *testing.T) {
	svc, _, version := populated(t)
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	const total = maxPendingDrafts + 20
	ids := make([]string, 0, total)
	for i := range total {
		now = now.Add(time.Second)
		draft, err := svc.PrepareDraft(Record{ID: "phone", Fields: map[string]string{"phone": fmt.Sprintf("1380000%04d", i)}})
		if err != nil {
			t.Fatalf("PrepareDraft %d: %v", i, err)
		}
		ids = append(ids, draft.DraftID)
	}
	svc.draftMu.Lock()
	pendingCount := len(svc.drafts)
	svc.draftMu.Unlock()
	if pendingCount != maxPendingDrafts {
		t.Fatalf("pending draft count = %d, want %d", pendingCount, maxPendingDrafts)
	}
	for i := range 20 {
		if _, err := svc.ValidateDraft(ids[i], version); !errors.Is(err, ErrInvalid) {
			t.Fatalf("evicted draft %d still valid: %v", i, err)
		}
	}
	for i := 20; i < total; i++ {
		if _, err := svc.ValidateDraft(ids[i], version); err != nil {
			t.Fatalf("retained draft %d invalid: %v", i, err)
		}
	}

	svc.ClearPendingDrafts()
	if _, err := svc.ValidateDraft(ids[total-1], version); !errors.Is(err, ErrInvalid) {
		t.Fatalf("draft survived ClearPendingDrafts: %v", err)
	}
}

func TestCustomTemplateRejectsKeyMaterialInAllFields(t *testing.T) {
	svc, _, version := populated(t)
	cases := []struct {
		name   string
		record Record
	}{
		{"title_api_key", Record{ID: "c1", SubjectID: "self", TemplateID: "custom", Title: "My api_key", Fields: map[string]string{"category": "Notes", "value_1": "ok"}}},
		{"alias_private_key", Record{ID: "c2", SubjectID: "self", TemplateID: "custom", Title: "Notes", Alias: "private_key", Fields: map[string]string{"category": "Notes"}}},
		{"tag_token", Record{ID: "c3", SubjectID: "self", TemplateID: "custom", Title: "Notes", Tags: []string{"access_token"}, Fields: map[string]string{"category": "Notes"}}},
		{"category_secret_key", Record{ID: "c4", SubjectID: "self", TemplateID: "custom", Title: "Notes", Fields: map[string]string{"category": "secret_key"}}},
		{"label_vault_key", Record{ID: "c5", SubjectID: "self", TemplateID: "custom", Title: "Notes", Fields: map[string]string{"label_1": "vault_key", "value_1": "abc"}}},
		{"value_passphrase", Record{ID: "c6", SubjectID: "self", TemplateID: "custom", Title: "Notes", Fields: map[string]string{"label_1": "Note", "value_1": "my passphrase"}}},
		{"value_cn_private_key", Record{ID: "c7", SubjectID: "self", TemplateID: "custom", Title: "Notes", Fields: map[string]string{"label_1": "备注", "value_1": "这是私钥内容"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.Save(ActorOwnerUI, version, Change{Record: &tc.record}); !errors.Is(err, ErrForbidden) {
				t.Fatalf("custom record %s accepted by Save: %v, want ErrForbidden", tc.name, err)
			}
			if _, err := svc.SaveRecord(ActorOwnerUI, version, tc.record, "Myself"); !errors.Is(err, ErrForbidden) {
				t.Fatalf("custom record %s accepted by SaveRecord: %v, want ErrForbidden", tc.name, err)
			}
		})
	}
	// EditRecord must also reject creating or updating custom records with keyMaterial.
	badTitle := "My API key"
	if _, _, err := svc.EditRecord(ActorOwnerUI, version, RecordEdit{
		TemplateID: "custom",
		SubjectID:  "self",
		Title:      &badTitle,
		Fields:     map[string]string{"category": "Notes", "value_1": "ok"},
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("EditRecord custom create with keyMaterial = %v, want ErrForbidden", err)
	}
	if _, err := svc.PrepareDraft(Record{
		TemplateID: "custom",
		Title:      "Notes",
		Fields:     map[string]string{"label_1": "API key", "value_1": "value"},
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("PrepareDraft custom create with keyMaterial = %v, want ErrForbidden", err)
	}
}

func TestLegacyCustomRecordWithKeyMaterialRemainsReadableWhileNewWritesRejected(t *testing.T) {
	st := &memoryStore{}
	legacySnapshot := `{
		"schema": 1,
		"subjects": {"subj_self": {"id": "subj_self", "kind": "person", "title": "Myself"}},
		"records": {
			"rec_legacy": {
				"id": "rec_legacy",
				"template_id": "custom",
				"subject_id": "subj_self",
				"title": "Legacy Notes",
				"fields": {"label_1": "API key", "value_1": "docs reference"}
			},
			"rec_contact": {
				"id": "rec_contact",
				"template_id": "contact",
				"subject_id": "subj_self",
				"title": "Primary Contact",
				"fields": {"phone": "13800138000"}
			}
		},
		"profiles": {}
	}`
	version, err := st.Save(0, []byte(legacySnapshot))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(st)

	// Legacy vault must load cleanly for inspection, projection, and unrelated mutations.
	owner, err := svc.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatalf("InspectOwner on legacy vault with custom keyMaterial label failed: %v", err)
	}
	if len(owner.Records) != 2 {
		t.Fatalf("InspectOwner records = %d, want 2", len(owner.Records))
	}
	if proj, err := svc.Project(Selection{RecordID: "rec_legacy", Fields: []string{"label_1"}}, View{Channel: ChannelOwnerUI, Reveal: true, ViewerDeviceID: "dev_0123456789ab"}); err != nil || proj.Text != "API key" {
		t.Fatalf("Project legacy custom record = (%+v, %v), want readable", proj, err)
	}
	// Unrelated writes (updating another record, sensitivity, pin) continue working.
	_, version, err = svc.EditRecord(ActorOwnerUI, version, RecordEdit{
		ID:     "rec_contact",
		Fields: map[string]string{"phone": "13900139000"},
	})
	if err != nil {
		t.Fatalf("EditRecord on unrelated record in legacy vault failed: %v", err)
	}
	version, _, err = svc.TogglePin(ActorOwnerUI, version, PinTarget{RecordID: "rec_legacy"})
	if err != nil {
		t.Fatalf("TogglePin on legacy custom record failed: %v", err)
	}
	version, err = svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
		RecordID: "rec_legacy", FieldKey: "value_1", Level: L3,
	})
	if err != nil {
		t.Fatalf("SetSensitivity on legacy custom record failed: %v", err)
	}

	// Attempting to write new or retained keyMaterial into custom records is rejected.
	if _, _, err := svc.EditRecord(ActorOwnerUI, version, RecordEdit{
		ID:     "rec_legacy",
		Fields: map[string]string{"value_1": "still references api_key"},
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("EditRecord retaining/adding keyMaterial on custom record = %v, want ErrForbidden", err)
	}
	if _, err := svc.Save(ActorOwnerUI, version, Change{Record: &Record{
		ID: "rec_new_bad", SubjectID: "subj_self", TemplateID: "custom", Title: "New",
		Fields: map[string]string{"label_1": "API key", "value_1": "abc"},
	}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Save new custom record with keyMaterial = %v, want ErrForbidden", err)
	}

	// Cleaning the legacy custom record removes the keyMaterial and succeeds.
	_, version, err = svc.EditRecord(ActorOwnerUI, version, RecordEdit{
		ID:     "rec_legacy",
		Fields: map[string]string{"label_1": "Docs tag", "value_1": "clean note"},
	})
	if err != nil {
		t.Fatalf("EditRecord cleaning legacy custom record failed: %v", err)
	}
	if _, err := svc.Delete(ActorOwnerUI, version, DeleteTarget{RecordID: "rec_legacy"}); err != nil {
		t.Fatalf("Delete legacy custom record failed: %v", err)
	}
}

func writeLegacyVaultKeyFileForService(t *testing.T, dir, keyHex string, payload []byte) {
	t.Helper()
	keyBytes, err := hex.DecodeString(keyHex)
	if err != nil {
		t.Fatal(err)
	}
	type header struct {
		Magic   [4]byte
		Format  uint32
		KeyMode uint8
		ID      [16]byte
		Version uint64
	}
	var id [16]byte
	id[0] = 0x77
	meta := header{Magic: [4]byte{'P', 'V', 'L', 'T'}, Format: 1, KeyMode: 1, ID: id, Version: 1}
	aad, err := binary.Append(nil, binary.BigEndian, meta)
	if err != nil {
		t.Fatal(err)
	}
	dek := make([]byte, 32)
	dek[0] = 0x55
	wrapBlock, err := aes.NewCipher(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := cipher.NewGCMWithRandomNonce(wrapBlock)
	if err != nil {
		t.Fatal(err)
	}
	dataBlock, err := aes.NewCipher(dek)
	if err != nil {
		t.Fatal(err)
	}
	dataGCM, err := cipher.NewGCMWithRandomNonce(dataBlock)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := wrapper.Seal(nil, nil, dek, aad)
	sealed := dataGCM.Seal(nil, nil, payload, aad)
	raw := slices.Concat(aad, wrapped, sealed)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vault.pv"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyOversizedVaultAllowsIncrementalRecordDeletion(t *testing.T) {
	dir := t.TempDir()
	keyHex := strings.Repeat("ab", 32)
	// Build a pre-existing ~34.5 MiB vault with multiple records so deleting one
	// record still leaves the vault > 32 MiB and requires incremental cleanup.
	baseNote := strings.Repeat("n", 30<<20)
	chunkNote := strings.Repeat("x", (1536 << 10)) // 1.5 MiB each
	snap := snapshot{
		Schema: 1,
		Subjects: map[string]Subject{
			"subj_self": {ID: "subj_self", Kind: Person, Title: "Myself"},
		},
		Records: map[string]Record{
			"rec_base": {ID: "rec_base", SubjectID: "subj_self", TemplateID: "utility_account", Title: "Base", Fields: map[string]string{"note": baseNote}},
			"rec_1":    {ID: "rec_1", SubjectID: "subj_self", TemplateID: "utility_account", Title: "Chunk 1", Fields: map[string]string{"note": chunkNote}},
			"rec_2":    {ID: "rec_2", SubjectID: "subj_self", TemplateID: "utility_account", Title: "Chunk 2", Fields: map[string]string{"note": chunkNote}},
			"rec_3":    {ID: "rec_3", SubjectID: "subj_self", TemplateID: "utility_account", Title: "Chunk 3", Fields: map[string]string{"note": chunkNote}},
		},
		Profiles: map[string]Profile{},
	}
	payload, err := json.Marshal(&snap)
	if err != nil {
		t.Fatal(err)
	}
	writeLegacyVaultKeyFileForService(t, dir, keyHex, payload)

	st, err := store.Open(dir, keyHex)
	if err != nil {
		t.Fatalf("store.Open oversized legacy vault: %v", err)
	}
	svc := NewService(st)

	owner, err := svc.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil || len(owner.Records) != 4 || owner.Version != 1 {
		t.Fatalf("InspectOwner oversized legacy vault = (records=%d, v=%d, err=%v)", len(owner.Records), owner.Version, err)
	}

	// Adding a new record while already oversized must be rejected with ErrVaultTooLarge.
	if _, err := svc.Save(ActorOwnerUI, owner.Version, Change{Record: &Record{
		ID: "rec_grow", SubjectID: "subj_self", TemplateID: "contact", Title: "Extra",
		Fields: map[string]string{"phone": "13800138000"},
	}}); !errors.Is(err, store.ErrVaultTooLarge) {
		t.Fatalf("Save growing oversized legacy vault = %v, want store.ErrVaultTooLarge", err)
	}

	// Deleting rec_1 shrinks ~34.5 MiB -> ~33.0 MiB (still > 32 MiB) and must succeed.
	v, err := svc.Delete(ActorOwnerUI, owner.Version, DeleteTarget{RecordID: "rec_1"})
	if err != nil || v != 2 {
		t.Fatalf("first Delete on oversized legacy vault = (%d, %v), want (2, nil)", v, err)
	}
	// Deleting rec_2 shrinks ~33.0 MiB -> ~31.5 MiB (<= 32 MiB, converged) and must succeed.
	v, err = svc.Delete(ActorOwnerUI, v, DeleteTarget{RecordID: "rec_2"})
	if err != nil || v != 3 {
		t.Fatalf("second Delete converging legacy vault = (%d, %v), want (3, nil)", v, err)
	}

	// Once converged below 32 MiB, trying to add a 1.5 MiB record that pushes it back
	// above 32 MiB must be strictly rejected.
	if _, err := svc.Save(ActorOwnerUI, v, Change{Record: &Record{
		ID: "rec_regrow", SubjectID: "subj_self", TemplateID: "utility_account", Title: "Regrow",
		Fields: map[string]string{"note": chunkNote},
	}}); !errors.Is(err, store.ErrVaultTooLarge) {
		t.Fatalf("Save regrowing converged vault above 32MiB = %v, want store.ErrVaultTooLarge", err)
	}

	// Normal small writes within 32 MiB work again after convergence.
	v, err = svc.Save(ActorOwnerUI, v, Change{Record: &Record{
		ID: "rec_small", SubjectID: "subj_self", TemplateID: "contact", Title: "Primary",
		Fields: map[string]string{"phone": "13800138000"},
	}})
	if err != nil || v != 4 {
		t.Fatalf("normal Save after convergence = (%d, %v), want (4, nil)", v, err)
	}
}

func TestBeginOneTimeRevealAbortRollsBackAndConcurrentWaitersRespectOutcome(t *testing.T) {
	svc, _, _ := populated(t)
	sel := Selection{RecordID: "phone", Fields: []string{"phone"}}

	// Aborting before commit must not consume requestID.
	reveal, err := svc.BeginOneTimeReveal(sel, "req_abortable")
	if err != nil || reveal.Projection.Text != "00012345678" {
		t.Fatalf("BeginOneTimeReveal = (%+v, %v), want plaintext", reveal, err)
	}
	waiterDone := make(chan struct {
		text string
		err  error
	}, 1)
	go func() {
		r, err := svc.BeginOneTimeReveal(sel, "req_abortable")
		if err != nil {
			waiterDone <- struct {
				text string
				err  error
			}{"", err}
			return
		}
		r.Commit()
		r.Abort() // idempotent no-op after Commit
		waiterDone <- struct {
			text string
			err  error
		}{r.Projection.Text, nil}
	}()

	// Let the concurrent waiter block on plaintextInFlight, then abort the first attempt.
	time.Sleep(5 * time.Millisecond)
	select {
	case res := <-waiterDone:
		t.Fatalf("waiter returned before first reveal aborted: %+v", res)
	default:
	}
	reveal.Abort()
	reveal.Abort()  // idempotent
	reveal.Commit() // idempotent no-op after Abort

	res := <-waiterDone
	if res.err != nil || res.text != "00012345678" {
		t.Fatalf("waiter after Abort = (%q, %v), want plaintext success", res.text, res.err)
	}
	// Once committed by the waiter, subsequent replay must fail with ErrReplay.
	if _, err := svc.BeginOneTimeReveal(sel, "req_abortable"); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay after waiter Commit = %v, want ErrReplay", err)
	}

	// Verify a concurrent waiter blocked on an in-flight reveal receives ErrReplay when committed.
	first, err := svc.BeginOneTimeReveal(sel, "req_commit_waiter")
	if err != nil {
		t.Fatalf("BeginOneTimeReveal req_commit_waiter: %v", err)
	}
	commitWaiterErr := make(chan error, 1)
	go func() {
		_, err := svc.BeginOneTimeReveal(sel, "req_commit_waiter")
		commitWaiterErr <- err
	}()
	time.Sleep(5 * time.Millisecond)
	select {
	case err := <-commitWaiterErr:
		t.Fatalf("waiter returned before Commit: %v", err)
	default:
	}
	first.Commit()
	if err := <-commitWaiterErr; !errors.Is(err, ErrReplay) {
		t.Fatalf("waiter after Commit = %v, want ErrReplay", err)
	}

	svc.ledger.mu.Lock()
	inFlight := len(svc.ledger.plaintextInFlight)
	svc.ledger.mu.Unlock()
	if inFlight != 0 {
		t.Fatalf("plaintextInFlight leaked %d entries", inFlight)
	}
}

func TestDerivedTitleHidesL3PhoneMask(t *testing.T) {
	svc := NewService(&memoryStore{})
	version := save(t, svc, 0, Change{Subject: &Subject{ID: "self", Kind: Person, Title: "Myself"}})
	version = save(t, svc, version, Change{Record: &Record{
		ID: "contact_l3", SubjectID: "self", TemplateID: "contact",
		Fields: map[string]string{"phone": "13812345678"},
	}})

	before, err := svc.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Records) != 1 || before.Records[0].Title != "138****5678" {
		t.Fatalf("L2 auto title = %+v, want 138****5678", before.Records)
	}

	version, err = svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
		RecordID: "contact_l3", FieldKey: "phone", Level: L3,
	})
	if err != nil {
		t.Fatal(err)
	}
	after, err := svc.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Records) != 1 || after.Records[0].Title != "联系方式" || strings.Contains(after.Records[0].Title, "5678") {
		t.Fatalf("L3 phone auto title leaked mask: %+v", after.Records[0].Title)
	}
}

// TestDraftAndPlaintextReplayStateMachineProperty verifies bounded draft queue,
// one-time plaintext replay protection, and sensitivity isolation against an
// explicit reference model across rapid-generated transitions.
func TestDraftAndPlaintextReplayStateMachineProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		svc, _, version := populated(t)
		now := time.Date(2027, 2, 1, 9, 0, 0, 0, time.UTC)
		svc.now = func() time.Time { return now }

		type modelDraft struct {
			id      string
			version uint64
			expires time.Time
			phone   string
		}
		modelDrafts := map[string]modelDraft{}
		consumedPlaintext := map[string]bool{}
		consumedDraftReqs := map[string]bool{}
		phoneLevel := L2
		phoneValue := "00012345678"
		var knownDraftIDs []string
		var knownReqIDs []string
		seq := 0

		steps := rapid.IntRange(25, 45).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 6).Draw(rt, "op")
			switch op {
			case 0: // PrepareDraft
				seq++
				nextPhone := fmt.Sprintf("138%08d", seq)
				draft, err := svc.PrepareDraft(Record{ID: "phone", Fields: map[string]string{"phone": nextPhone}})
				if phoneLevel == L3 {
					if !errors.Is(err, ErrForbidden) {
						rt.Fatalf("PrepareDraft on L3 phone = %v, want ErrForbidden", err)
					}
					break
				}
				if err != nil {
					rt.Fatalf("PrepareDraft on L2 phone failed: %v", err)
				}
				for id, d := range modelDrafts {
					if !now.Before(d.expires) {
						delete(modelDrafts, id)
					}
				}
				for len(modelDrafts) >= maxPendingDrafts {
					var oldestID string
					var oldestExp time.Time
					for id, d := range modelDrafts {
						if oldestID == "" || d.expires.Before(oldestExp) || (d.expires.Equal(oldestExp) && id < oldestID) {
							oldestID = id
							oldestExp = d.expires
						}
					}
					delete(modelDrafts, oldestID)
				}
				modelDrafts[draft.DraftID] = modelDraft{id: draft.DraftID, version: version, expires: now.Add(15 * time.Minute), phone: nextPhone}
				knownDraftIDs = append(knownDraftIDs, draft.DraftID)

			case 1: // CommitDraft
				if len(knownDraftIDs) == 0 {
					continue
				}
				did := knownDraftIDs[rapid.IntRange(0, len(knownDraftIDs)-1).Draw(rt, "draftIdx")]
				seq++
				reqID := fmt.Sprintf("draft_req_%d", seq)
				if len(consumedDraftReqs) > 0 && rapid.Bool().Draw(rt, "reuseDraftReq") {
					for existing := range consumedDraftReqs {
						reqID = existing
						break
					}
				}
				receipt, err := svc.CommitDraft(did, version, reqID)
				md, exists := modelDrafts[did]
				switch {
				case !exists:
					if !errors.Is(err, ErrInvalid) {
						rt.Fatalf("CommitDraft missing draft = %v, want ErrInvalid", err)
					}
				case md.version != version:
					if !errors.Is(err, ErrConflict) {
						rt.Fatalf("CommitDraft stale version = %v, want ErrConflict", err)
					}
				case !now.Before(md.expires):
					if !errors.Is(err, ErrExpired) {
						rt.Fatalf("CommitDraft expired = %v, want ErrExpired", err)
					}
				case consumedDraftReqs[reqID]:
					if !errors.Is(err, ErrReplay) {
						rt.Fatalf("CommitDraft replay = %v, want ErrReplay", err)
					}
				default:
					if phoneLevel == L3 {
						delete(modelDrafts, did)
						if !errors.Is(err, ErrForbidden) {
							rt.Fatalf("CommitDraft on L3 = %v, want ErrForbidden", err)
						}
					} else {
						if err != nil || receipt.Version != version+1 {
							rt.Fatalf("CommitDraft valid = (%+v, %v), want v%d", receipt, err, version+1)
						}
						delete(modelDrafts, did)
						consumedDraftReqs[reqID] = true
						phoneValue = md.phone
						version = receipt.Version
					}
				}

			case 2: // ProjectOneTime
				var reqID string
				if len(knownReqIDs) > 0 && rapid.Bool().Draw(rt, "replayPlaintext") {
					reqID = knownReqIDs[rapid.IntRange(0, len(knownReqIDs)-1).Draw(rt, "ptIdx")]
				} else {
					seq++
					reqID = fmt.Sprintf("pt_req_%d", seq)
					knownReqIDs = append(knownReqIDs, reqID)
				}
				got, err := svc.ProjectOneTime(Selection{RecordID: "phone", Fields: []string{"phone"}}, reqID)
				switch {
				case consumedPlaintext[reqID]:
					if !errors.Is(err, ErrReplay) || got != (Projection{}) {
						rt.Fatalf("ProjectOneTime replay %q = (%+v, %v), want ErrReplay", reqID, got, err)
					}
				case phoneLevel == L3:
					if !errors.Is(err, ErrForbidden) || got != (Projection{}) {
						rt.Fatalf("ProjectOneTime on L3 = (%+v, %v), want ErrForbidden", got, err)
					}
				default:
					if err != nil || got.Text != phoneValue {
						rt.Fatalf("ProjectOneTime valid = (%+v, %v), want %q", got, err, phoneValue)
					}
					consumedPlaintext[reqID] = true
				}

			case 3: // Toggle phone sensitivity L2 <-> L3
				nextLevel := L3
				if phoneLevel == L3 {
					nextLevel = L2
				}
				nextVer, err := svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
					RecordID: "phone", FieldKey: "phone", Level: nextLevel,
				})
				if err != nil || nextVer != version+1 {
					rt.Fatalf("SetSensitivity(%d) = (%d, %v)", nextLevel, nextVer, err)
				}
				version = nextVer
				phoneLevel = nextLevel

			case 4: // ClearPendingDrafts
				svc.ClearPendingDrafts()
				clear(modelDrafts)

			case 5: // Advance clock
				delta := time.Duration(rapid.IntRange(1, 20).Draw(rt, "mins")) * time.Minute
				now = now.Add(delta)

			case 6: // BeginOneTimeReveal + Abort (must never consume requestID)
				var reqID string
				if len(knownReqIDs) > 0 && rapid.Bool().Draw(rt, "abortExisting") {
					reqID = knownReqIDs[rapid.IntRange(0, len(knownReqIDs)-1).Draw(rt, "abortIdx")]
				} else {
					seq++
					reqID = fmt.Sprintf("pt_abort_%d", seq)
					knownReqIDs = append(knownReqIDs, reqID)
				}
				reveal, err := svc.BeginOneTimeReveal(Selection{RecordID: "phone", Fields: []string{"phone"}}, reqID)
				switch {
				case consumedPlaintext[reqID]:
					if !errors.Is(err, ErrReplay) || reveal != nil {
						rt.Fatalf("BeginOneTimeReveal replay %q = (%+v, %v), want ErrReplay", reqID, reveal, err)
					}
				case phoneLevel == L3:
					if !errors.Is(err, ErrForbidden) || reveal != nil {
						rt.Fatalf("BeginOneTimeReveal on L3 = (%+v, %v), want ErrForbidden", reveal, err)
					}
				default:
					if err != nil || reveal == nil || reveal.Projection.Text != phoneValue {
						rt.Fatalf("BeginOneTimeReveal valid = (%+v, %v), want %q", reveal, err, phoneValue)
					}
					reveal.Abort()
				}
			}

			// Structural invariants after every step.
			svc.draftMu.Lock()
			draftCount := len(svc.drafts)
			svc.draftMu.Unlock()
			svc.ledger.mu.Lock()
			ptCount := len(svc.ledger.plaintextReqs)
			inFlightCount := len(svc.ledger.plaintextInFlight)
			svc.ledger.mu.Unlock()
			if draftCount > maxPendingDrafts {
				rt.Fatalf("draft queue exceeded bound: %d > %d", draftCount, maxPendingDrafts)
			}
			if ptCount > maxPlaintextRequests {
				rt.Fatalf("plaintext replay table exceeded bound: %d > %d", ptCount, maxPlaintextRequests)
			}
			if inFlightCount != 0 {
				rt.Fatalf("plaintext in-flight table leaked %d entries", inFlightCount)
			}
		}
	})
}

type failOnceCommitStore struct {
	*memoryStore
	failNextSave bool
}

func (s *failOnceCommitStore) Save(expectedVersion uint64, payload []byte) (uint64, error) {
	if s.failNextSave {
		s.failNextSave = false
		return 0, errors.New("ambiguous disk error")
	}
	return s.memoryStore.Save(expectedVersion, payload)
}

func TestSharedRequestLedgerSerializesAcrossServicesAndPreservesUncertain(t *testing.T) {
	baseSvc, mem, version := populated(t)
	_ = baseSvc
	st := &failOnceCommitStore{memoryStore: mem}
	ledger := NewRequestLedger()
	svc1 := NewServiceWithLedger(st, ledger)
	svc2 := NewServiceWithLedger(st, ledger)
	sel := Selection{RecordID: "phone", Fields: []string{"phone"}}

	// 1. Concurrent one-time reveals across two distinct Service instances sharing
	//    one RequestLedger must release plaintext at most once.
	const workers = 12
	start := make(chan struct{})
	results := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			svc := svc1
			if i%2 == 1 {
				svc = svc2
			}
			got, err := svc.ProjectOneTime(sel, "req_cross_service")
			if err == nil && got.Text != "00012345678" {
				results <- fmt.Errorf("unexpected text %q", got.Text)
				return
			}
			results <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	wins, replays := 0, 0
	for err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrReplay):
			replays++
		default:
			t.Fatalf("unexpected cross-service error: %v", err)
		}
	}
	if wins != 1 || replays != workers-1 {
		t.Fatalf("cross-service ProjectOneTime wins=%d replays=%d, want 1/%d", wins, replays, workers-1)
	}

	// 2. Abort on svc1 releases reservation for svc2; Commit on svc2 blocks svc1.
	rev1, err := svc1.BeginOneTimeReveal(sel, "req_abort_then_commit")
	if err != nil {
		t.Fatalf("svc1 BeginOneTimeReveal: %v", err)
	}
	rev1.Abort()
	rev2, err := svc2.BeginOneTimeReveal(sel, "req_abort_then_commit")
	if err != nil || rev2.Projection.Text != "00012345678" {
		t.Fatalf("svc2 BeginOneTimeReveal after svc1 Abort = (%+v, %v)", rev2, err)
	}
	rev2.Commit()
	if _, err := svc1.BeginOneTimeReveal(sel, "req_abort_then_commit"); !errors.Is(err, ErrReplay) {
		t.Fatalf("svc1 replay after svc2 Commit = %v, want ErrReplay", err)
	}

	// 3. Uncertain CommitDraft recorded on svc1 must still block replay on svc2.
	draft1, err := svc1.PrepareDraft(Record{ID: "phone", Fields: map[string]string{"phone": "13900001111"}})
	if err != nil {
		t.Fatal(err)
	}
	st.failNextSave = true
	if _, err := svc1.CommitDraft(draft1.DraftID, version, "req_uncertain_shared"); !errors.Is(err, ErrUncertain) {
		t.Fatalf("ambiguous CommitDraft = %v, want ErrUncertain", err)
	}
	draft2, err := svc2.PrepareDraft(Record{ID: "phone", Fields: map[string]string{"phone": "13900002222"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.CommitDraft(draft2.DraftID, version, "req_uncertain_shared"); !errors.Is(err, ErrReplay) {
		t.Fatalf("svc2 replay of uncertain request = %v, want ErrReplay", err)
	}

	ledger.mu.Lock()
	inFlight := len(ledger.plaintextInFlight)
	ledger.mu.Unlock()
	if inFlight != 0 {
		t.Fatalf("shared ledger leaked %d in-flight entries", inFlight)
	}
}

// TestSharedRequestLedgerAcrossServiceRecreationProperty uses rapid to verify
// that recreating Service instances (modeling lock/unlock and reload cycles)
// against one shared RequestLedger preserves exact one-time reveal replay
// protection, abort rollback, and bounded ledger memory invariants.
func TestSharedRequestLedgerAcrossServiceRecreationProperty(t *testing.T) {
	type coverage struct {
		reveals   int
		replays   int
		aborts    int
		recreates int
		l3Rejects int
		uncertain int
	}
	var cov coverage

	rapid.Check(t, func(rt *rapid.T) {
		_, mem, version := populated(t)
		st := &failOnceCommitStore{memoryStore: mem}
		ledger := NewRequestLedger()
		svc := NewServiceWithLedger(st, ledger)
		sel := Selection{RecordID: "phone", Fields: []string{"phone"}}

		consumed := map[string]bool{}
		uncertainReqs := map[string]bool{}
		phoneL3 := false
		var knownPT []string
		seq := 0

		steps := rapid.IntRange(25, 45).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			switch op {
			case 0: // Recreate Service (simulates lock/unlock or reload)
				svc = NewServiceWithLedger(st, ledger)
				cov.recreates++

			case 1: // One-time reveal commit (fresh or replayed)
				var reqID string
				if len(knownPT) > 0 && rapid.Bool().Draw(rt, "reusePT") {
					reqID = knownPT[rapid.IntRange(0, len(knownPT)-1).Draw(rt, "ptIdx")]
				} else {
					seq++
					reqID = fmt.Sprintf("pt_%d", seq)
					knownPT = append(knownPT, reqID)
				}
				got, err := svc.ProjectOneTime(sel, reqID)
				switch {
				case consumed[reqID]:
					if !errors.Is(err, ErrReplay) || got != (Projection{}) {
						rt.Fatalf("replayed %q after recreate = (%+v, %v), want ErrReplay", reqID, got, err)
					}
					cov.replays++
				case phoneL3:
					if !errors.Is(err, ErrForbidden) || got != (Projection{}) {
						rt.Fatalf("L3 reveal = (%+v, %v), want ErrForbidden", got, err)
					}
					cov.l3Rejects++
				default:
					if err != nil || got.Text != "00012345678" {
						rt.Fatalf("valid reveal = (%+v, %v)", got, err)
					}
					consumed[reqID] = true
					cov.reveals++
				}

			case 2: // BeginOneTimeReveal + Abort (must not consume requestID)
				var reqID string
				if len(knownPT) > 0 && rapid.Bool().Draw(rt, "abortReuse") {
					reqID = knownPT[rapid.IntRange(0, len(knownPT)-1).Draw(rt, "abortIdx")]
				} else {
					seq++
					reqID = fmt.Sprintf("pt_abort_%d", seq)
					knownPT = append(knownPT, reqID)
				}
				rev, err := svc.BeginOneTimeReveal(sel, reqID)
				switch {
				case consumed[reqID]:
					if !errors.Is(err, ErrReplay) || rev != nil {
						rt.Fatalf("abort-path replay %q = (%+v, %v), want ErrReplay", reqID, rev, err)
					}
					cov.replays++
				case phoneL3:
					if !errors.Is(err, ErrForbidden) || rev != nil {
						rt.Fatalf("abort-path L3 = (%+v, %v), want ErrForbidden", rev, err)
					}
					cov.l3Rejects++
				default:
					if err != nil || rev == nil {
						rt.Fatalf("abort-path BeginOneTimeReveal = (%+v, %v)", rev, err)
					}
					rev.Abort()
					cov.aborts++
				}

			case 3: // Toggle phone L2 <-> L3
				target := L3
				if phoneL3 {
					target = L2
				}
				nextVer, err := svc.SetSensitivity(ActorOwnerUI, version, SensitivityChange{
					RecordID: "phone", FieldKey: "phone", Level: target,
				})
				if err != nil {
					rt.Fatalf("SetSensitivity: %v", err)
				}
				version = nextVer
				phoneL3 = target == L3

			case 4: // Ambiguous CommitDraft -> uncertain persists across recreate
				if phoneL3 {
					continue
				}
				seq++
				reqID := fmt.Sprintf("draft_unc_%d", seq)
				draft, err := svc.PrepareDraft(Record{ID: "phone", Fields: map[string]string{"phone": "00012345678"}})
				if err != nil {
					rt.Fatalf("PrepareDraft: %v", err)
				}
				st.failNextSave = true
				if _, err := svc.CommitDraft(draft.DraftID, version, reqID); !errors.Is(err, ErrUncertain) {
					rt.Fatalf("ambiguous CommitDraft = %v, want ErrUncertain", err)
				}
				uncertainReqs[reqID] = true
				cov.uncertain++

			case 5: // Attempt to reuse an uncertain draft requestID after recreate
				if phoneL3 || len(uncertainReqs) == 0 {
					continue
				}
				var reqID string
				for id := range uncertainReqs {
					reqID = id
					break
				}
				draft, err := svc.PrepareDraft(Record{ID: "phone", Fields: map[string]string{"phone": "00012345678"}})
				if err != nil {
					rt.Fatalf("PrepareDraft for uncertain replay: %v", err)
				}
				if _, err := svc.CommitDraft(draft.DraftID, version, reqID); !errors.Is(err, ErrReplay) {
					rt.Fatalf("replayed uncertain draft request %q = %v, want ErrReplay", reqID, err)
				}
			}

			ledger.mu.Lock()
			if len(ledger.plaintextReqs) > maxPlaintextRequests || len(ledger.uncertain) > maxUncertainRequests || len(ledger.plaintextInFlight) != 0 {
				ledger.mu.Unlock()
				rt.Fatalf("ledger bounds violated")
			}
			ledger.mu.Unlock()
		}
	})

	t.Logf("shared ledger coverage: %+v", cov)
	if cov.reveals == 0 || cov.replays == 0 || cov.aborts == 0 || cov.recreates == 0 || cov.l3Rejects == 0 || cov.uncertain == 0 {
		t.Fatalf("insufficient anti-vacuity coverage: %+v", cov)
	}
}
