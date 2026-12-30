package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestEvidenceBackupWholeDirectoryRestoreAndIntegrity(t *testing.T) {
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	if err := os.MkdirAll(filepath.Join(stateDir, "ledger"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"state.json":               []byte(`{"version":5}`),
		"ledger/ledger-state.json": []byte(`{"rules":{}}`),
	}
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(stateDir, rel), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backupRoot := filepath.Join(parent, "backup")
	backupState := filepath.Join(backupRoot, "state")
	if err := copyDirectory(stateDir, backupState); err != nil {
		t.Fatal(err)
	}
	if err := writeTreeSHA256(backupState, filepath.Join(backupRoot, "files.sha256")); err != nil {
		t.Fatal(err)
	}

	// Restore requires an applied-content manifest.
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err == nil {
		t.Fatal("restore succeeded without an applied-files manifest")
	}
	if err := writeTreeSHA256(stateDir, filepath.Join(backupRoot, "applied-files.sha256")); err != nil {
		t.Fatal(err)
	}

	// An extra unlisted file alone is a post-apply write and must be rejected.
	extraOnly := filepath.Join(stateDir, "extra-only-file")
	if err := os.WriteFile(extraOnly, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err == nil {
		t.Fatal("restore accepted an extra unlisted file after apply")
	}
	if err := os.Remove(extraOnly); err != nil {
		t.Fatal(err)
	}

	// Content changes after apply are rejected even when timestamps are arbitrary.
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), []byte(`{"version":5,"changed":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "extra-file"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err == nil {
		t.Fatal("restore accepted content that changed after apply")
	}
	if err := writeTreeSHA256(stateDir, filepath.Join(backupRoot, "applied-files.sha256")); err != nil {
		t.Fatal(err)
	}
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err != nil {
		t.Fatal(err)
	}
	for rel, want := range files {
		got, err := os.ReadFile(filepath.Join(stateDir, rel))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored %s = %q err=%v", rel, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(stateDir, "extra-file")); !os.IsNotExist(err) {
		t.Fatalf("extra file survived restore: %v", err)
	}

	// A changed backup fails checksum verification before touching live state.
	if err := os.WriteFile(filepath.Join(backupState, "state.json"), []byte(`{"version":5,"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err == nil {
		t.Fatal("tampered backup restored without error")
	}
}

func TestEvidenceRestoreCopyFailureLeavesLiveStateUntouched(t *testing.T) {
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := []byte(`{"version":5,"live":true}`)
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	backupRoot := filepath.Join(parent, "backup")
	backupState := filepath.Join(backupRoot, "state")
	if err := copyDirectory(stateDir, backupState); err != nil {
		t.Fatal(err)
	}
	if err := writeTreeSHA256(backupState, filepath.Join(backupRoot, "files.sha256")); err != nil {
		t.Fatal(err)
	}
	if err := writeTreeSHA256(stateDir, filepath.Join(backupRoot, "applied-files.sha256")); err != nil {
		t.Fatal(err)
	}

	oldCopy := copyDirectoryForEvidenceRestore
	copyDirectoryForEvidenceRestore = func(_, _ string) error { return errors.New("staged copy failed") }
	t.Cleanup(func() { copyDirectoryForEvidenceRestore = oldCopy })
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err == nil {
		t.Fatal("restore succeeded despite staged copy failure")
	}
	got, err := os.ReadFile(filepath.Join(stateDir, "state.json"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("live state changed: %q err=%v", got, err)
	}
}

func TestEvidenceBackupPathMustStayOutsideState(t *testing.T) {
	state := t.TempDir()
	if err := ensureOutsideState(state, filepath.Join(state, "backup")); err == nil {
		t.Fatal("backup inside state accepted")
	}
	if err := ensureOutsideState(state, state+".backup"); err != nil {
		t.Fatalf("sibling backup rejected: %v", err)
	}
}

func TestEvidenceBackfillReadOnlyVerifyKeepsColdKeepAndFiles(t *testing.T) {
	f := newStagedBackfillFixture(t)
	const keepID = "e-cold-keep-synthetic"
	st, err := store.OpenWithOptions(f.stateDir, store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	st.PutNewEntry(&entry.Entry{
		ID: keepID, Facet: entry.Interaction, Grain: entry.Action,
		Text: "synthetic old candidate kept hot by sidecar references", Status: entry.Candidate,
		Origin: entry.Behavior, Domain: entry.Work, Count: 1,
		First: "2026-08-01", Last: "2026-08-01", ActiveDays: []string{"2026-08-01"},
		Kinds: []string{entry.SrcChat},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/synthetic-cold-keep", Day: "2026-08-01", N: 1,
			Who: entry.WhoSelf, Role: "user", Quote: "synthetic cold-keep quote",
		}},
	})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ls := ledger.NewState()
	ls.Rules["lr-synthetic-cold-keep"] = &ledger.LedgerRule{
		ID: "lr-synthetic-cold-keep", Kind: ledger.KindRule, Status: ledger.StatusProposed,
		Origin: ledger.OriginExtracted, Text: "synthetic ledger reference to the cold-keep entry",
		EvidenceIDs: []string{keepID}, FirstSeen: "2026-08-01", LastEvidenceAt: "2026-08-01",
	}
	if err := ledger.SaveState(f.stateDir, ls); err != nil {
		t.Fatal(err)
	}
	ov := &overview.State{Version: 1, Patterns: map[string]*overview.Pattern{
		"ov-synthetic-cold-keep": {
			ID: "ov-synthetic-cold-keep", Lifecycle: "active",
			Text: "synthetic overview reference to the cold-keep entry", EvidenceIDs: []string{keepID},
		},
	}}
	rawOverview, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.stateDir, overview.File), rawOverview, 0o600); err != nil {
		t.Fatal(err)
	}
	beforeManifest, err := readEvidenceBackfillColdManifest(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}

	oldHook := beforeEvidenceBackfillPreservationCheck
	var beforeVerifyFiles map[string]string
	beforeEvidenceBackfillPreservationCheck = func(dir string) error {
		beforeVerifyFiles = snapshotStateTree(t, dir)
		return nil
	}
	t.Cleanup(func() { beforeEvidenceBackfillPreservationCheck = oldHook })
	if _, err := RunEvidenceBackfillCLI(EvidenceBackfillCLIOptions{
		StateDir: f.stateDir, InputPath: f.inputPath, BackupRoot: f.backupRoot,
	}); err != nil {
		t.Fatal(err)
	}
	afterManifest, err := readEvidenceBackfillColdManifest(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if afterManifest.Generation != beforeManifest.Generation+1 {
		t.Fatalf("cold generation %d -> %d, want exactly one retier", beforeManifest.Generation, afterManifest.Generation)
	}
	reopened, err := store.OpenWithOptions(f.stateDir, store.OpenOptions{LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	if reopened.S.Entries[keepID] == nil {
		_ = reopened.Close()
		t.Fatal("sidecar-referenced candidate moved out of the hot tier")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	afterVerifyFiles := snapshotStateTree(t, f.stateDir)
	if len(beforeVerifyFiles) != len(afterVerifyFiles) {
		t.Fatalf("read-only verification changed file count %d -> %d", len(beforeVerifyFiles), len(afterVerifyFiles))
	}
	for rel, sum := range beforeVerifyFiles {
		if afterVerifyFiles[rel] != sum {
			t.Fatalf("read-only verification changed %s", rel)
		}
	}
}

func TestDefaultEvidenceBackupRootLivesInExtensionsBackups(t *testing.T) {
	stateDir := filepath.Join(string(filepath.Separator), "volume1", "docker", "persona", "data", "extensions", "data", "enkeep-memory")
	got := defaultEvidenceBackupRoot(stateDir)
	wantParent := filepath.Join(string(filepath.Separator), "volume1", "docker", "persona", "data", "extensions", "backups")
	if filepath.Dir(got) != wantParent {
		t.Fatalf("default backup root = %s, want parent %s", got, wantParent)
	}
	if strings.HasPrefix(got, filepath.Dir(stateDir)+string(filepath.Separator)) {
		t.Fatalf("backup root %s sits beside live state under data", got)
	}
}

func TestEvidenceBackfillPreservationRejectsDigestOrEntryLoss(t *testing.T) {
	for _, tc := range []struct {
		name           string
		beforeManifest string
		afterManifest  string
		beforeSeg      string
		afterSeg       string
		kind           string
	}{
		{
			name: "digest body", kind: "digest_bodies",
			beforeManifest: `{"segments":[{"kind":"digest_bodies","file":"digest_bodies.seg"}],"counts":{"digest_bodies":1}}`,
			afterManifest:  `{"segments":[{"kind":"digest_bodies","file":"digest_bodies.seg"}],"counts":{"digest_bodies":0}}`,
			beforeSeg:      `{"k":"digest-synthetic","points":[{"text":"synthetic"}]}`, afterSeg: "",
		},
		{
			name: "entry", kind: "entries",
			beforeManifest: `{"segments":[{"kind":"entries","file":"entries.seg"}],"counts":{}}`,
			afterManifest:  `{"segments":[{"kind":"entries","file":"entries.seg"}],"counts":{}}`,
			beforeSeg:      `{"id":"e-synthetic-missing"}`, afterSeg: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			before := filepath.Join(parent, "before")
			after := filepath.Join(parent, "after")
			for _, dir := range []string{before, after} {
				if err := os.MkdirAll(filepath.Join(dir, "cold"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(before, "cold", "manifest.json"), []byte(tc.beforeManifest), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(after, "cold", "manifest.json"), []byte(tc.afterManifest), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(before, "cold", tc.kind+".seg"), []byte(tc.beforeSeg+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(after, "cold", tc.kind+".seg"), []byte(tc.afterSeg), 0o600); err != nil {
				t.Fatal(err)
			}
			beforeRecords := map[string]preservationRecord{}
			if tc.kind == "entries" {
				beforeRecords["e-synthetic-missing"] = preservationRecord{tokens: map[string]int{}}
			}
			if _, err := validateEvidenceBackfillPreservation(before, after, beforeRecords, map[string]preservationRecord{}); err == nil {
				t.Fatal("preservation validator accepted logical data loss")
			}
		})
	}
}

func rewriteJSONLinesForPreservationTest(path string, mutate func(map[string]any) bool) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	lines := bytes.Split(raw, []byte("\n"))
	changed := false
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			return false, err
		}
		if !mutate(rec) {
			continue
		}
		encoded, err := json.Marshal(rec)
		if err != nil {
			return false, err
		}
		lines[i] = encoded
		changed = true
		break
	}
	if !changed {
		return false, nil
	}
	return true, os.WriteFile(path, bytes.Join(lines, []byte("\n")), 0o600)
}

func removeOneEvidenceRowForPreservationTest(dir string) error {
	cold, err := readEvidenceBackfillColdManifest(dir)
	if err != nil {
		return err
	}
	paths := []string{
		evidenceBackfillSegmentPath(dir, cold, "evidence"),
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		for _, field := range []string{"evidence", "ev"} {
			changed, err := rewriteJSONLinesForPreservationTest(path, func(rec map[string]any) bool {
				rows, _ := rec[field].([]any)
				if len(rows) == 0 {
					return false
				}
				rec[field] = rows[:len(rows)-1]
				return true
			})
			if err != nil {
				return err
			}
			if changed {
				return nil
			}
		}
	}
	return errors.New("no evidence row found for loss injection")
}

func removeOneQuoteForPreservationTest(dir string) error {
	path := filepath.Join(dir, "quotes-v3.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := bytes.Split(raw, []byte("\n"))
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		lines = append(lines[:i], lines[i+1:]...)
		return os.WriteFile(path, bytes.Join(lines, []byte("\n")), 0o600)
	}
	return errors.New("no quote found for loss injection")
}

func hideEntryBehindStaleGenerationForPreservationTest(dir string) error {
	const target = "e-cold-synthetic"
	cold, err := readEvidenceBackfillColdManifest(dir)
	if err != nil {
		return err
	}
	path := evidenceBackfillSegmentPath(dir, cold, "entries")
	if path == "" {
		return errors.New("cold entries segment missing")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := bytes.Split(raw, []byte("\n"))
	var hidden []byte
	out := make([][]byte, 0, len(lines))
	for _, line := range lines {
		if bytes.Contains(line, []byte(`"id":"`+target+`"`)) {
			hidden = append([]byte(nil), line...)
			continue
		}
		out = append(out, line)
	}
	if hidden == nil {
		return errors.New("target entry not found in current cold generation")
	}
	if err := os.WriteFile(path, bytes.Join(out, []byte("\n")), 0o600); err != nil {
		return err
	}
	stale := filepath.Join(dir, "entries", "hot-entries-gen-1.jsonl")
	wrapped, err := json.Marshal(map[string]any{"id": target, "e": json.RawMessage(hidden)})
	if err != nil {
		return err
	}
	return os.WriteFile(stale, append(wrapped, '\n'), 0o600)
}

func mutateHotEntryThroughStoreForPreservationTest(dir string, removeEntry bool) error {
	st, err := store.OpenWithOptions(dir, store.OpenOptions{LazyLedgers: true})
	if err != nil {
		return err
	}
	const id = "e-hot-synthetic"
	releaseCold, err := st.AcquireCold()
	if err != nil {
		_ = st.Close()
		return err
	}
	if removeEntry {
		st.MutateEntry(id).Deleted = true
	} else {
		e := st.MutateEntry(id)
		if e == nil || len(e.Evidence) < 2 {
			_ = st.Close()
			return errors.New("hot fixture does not have two evidence rows")
		}
		e.Evidence = e.Evidence[:len(e.Evidence)-1]
	}
	if err := st.Save(); err != nil {
		releaseCold()
		_ = st.Close()
		return err
	}
	releaseCold()
	if err := st.ColdErr(); err != nil {
		_ = st.Close()
		return err
	}
	return st.Close()
}

func TestEvidenceBackfillRejectsEvidenceQuoteAndCurrentGenerationLoss(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(string) error
	}{
		{name: "evidence row", mutate: removeOneEvidenceRowForPreservationTest},
		{name: "quote", mutate: removeOneQuoteForPreservationTest},
		{name: "entry only in stale generation", mutate: hideEntryBehindStaleGenerationForPreservationTest},
		{name: "appended hot evidence loss", mutate: func(dir string) error {
			return mutateHotEntryThroughStoreForPreservationTest(dir, false)
		}},
		{name: "appended hot entry removal", mutate: func(dir string) error {
			return mutateHotEntryThroughStoreForPreservationTest(dir, true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStagedBackfillFixture(t)
			oldHook := beforeEvidenceBackfillPreservationCheck
			beforeEvidenceBackfillPreservationCheck = tc.mutate
			t.Cleanup(func() { beforeEvidenceBackfillPreservationCheck = oldHook })
			if _, err := RunEvidenceBackfillCLI(EvidenceBackfillCLIOptions{
				StateDir: f.stateDir, InputPath: f.inputPath, BackupRoot: f.backupRoot,
			}); err == nil {
				t.Fatal("apply accepted injected preservation loss")
			}
			assertStateTreeUnchanged(t, f.stateDir, f.before)
		})
	}
}

type stagedBackfillFixture struct {
	parent     string
	stateDir   string
	backupRoot string
	inputPath  string
	before     map[string]string
}

func newStagedBackfillFixture(t *testing.T) *stagedBackfillFixture {
	t.Helper()
	t.Setenv("ENKEEP_COLD_TIER", "on")
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	day := "2026-08-01"
	ref := "agents/host-a/session-synthetic"
	oldAttr := store.EvidenceAttribution{
		Speaker: norm.Me, Who: entry.WhoSelf, Role: "user",
		Authority: string(entry.AuthDirectSelfStatement), SessionClass: string(entry.SessionDirectHuman),
	}
	evAgent := entry.Evidence{
		Source: entry.SrcAgent, Ref: ref, Day: day, N: 1, QuoteRef: "qr-agent-synthetic",
		Speaker: oldAttr.Speaker, Who: oldAttr.Who, Role: oldAttr.Role,
		Authority: entry.SpeakerAuthority(oldAttr.Authority), SessionClass: entry.SessionClass(oldAttr.SessionClass),
		Quote: "synthetic quote for preservation audit",
	}
	evChat := entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/synthetic", Day: day, N: 2, QuoteRef: "qr-chat-synthetic",
		Speaker: oldAttr.Speaker, Who: oldAttr.Who, Role: oldAttr.Role,
		Authority: entry.SpeakerAuthority(oldAttr.Authority), SessionClass: entry.SessionClass(oldAttr.SessionClass),
	}
	st, err := store.OpenWithOptions(stateDir, store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	st.S.Digests["chats/synthetic@2026-08-01"] = &store.Digest{
		Chat: "chats/synthetic", Day: day, Key: "synthetic-digest-key",
		Points: []store.Point{{Text: "synthetic digest point"}}, Items: []string{"i-synthetic-digest"},
	}
	st.PutNewEntry(&entry.Entry{
		ID: "e-cold-synthetic", Facet: entry.Interaction, Grain: entry.Action,
		Text: "synthetic dormant action for cold backfill", Status: entry.Dormant,
		Origin: entry.Behavior, Domain: entry.Work, Count: 1,
		First: day, Last: day, ActiveDays: []string{day}, Kinds: []string{entry.SrcAgent, entry.SrcChat},
		Evidence: []entry.Evidence{evAgent, evChat},
		Claims: &entry.Claims{V: entry.ClaimsVersion, G: []entry.ClaimGroup{{
			ID: "g-synthetic",
			P:  []entry.ClaimCoord{{S: entry.SrcAgent, RK: "agents", T: ref}},
			U:  []entry.ClaimUnit{{R: ref, X: []entry.ClaimUnitCoord{{I: 0, D: day + ":0"}}}},
		}}},
	})
	evHot := evChat
	evHot.Ref = "chats/synthetic-hot-preservation"
	evHot.N = 20
	st.PutNewEntry(&entry.Entry{
		ID: "e-hot-synthetic", Facet: entry.Interaction, Grain: entry.Action,
		Text: "synthetic recent hot entry for preservation audit", Status: entry.Stable,
		Origin: entry.Behavior, Domain: entry.Work, Count: 1,
		First: "2026-12-29", Last: "2026-12-29", ActiveDays: []string{"2026-12-29"},
		Kinds: []string{entry.SrcChat}, Evidence: []entry.Evidence{evHot, func() entry.Evidence {
			second := evHot
			second.N = 21
			second.Quote = "second synthetic hot quote for preservation audit"
			return second
		}()},
	})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier("2026-12-29"); err != nil {
		t.Fatal(err)
	}
	if !st.HasColdTier() {
		t.Fatal("fixture did not create a cold tier")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ledger.SaveState(stateDir, ledger.NewState()); err != nil {
		t.Fatal(err)
	}

	rows := []store.EvidenceBackfillRow{
		{
			EntryID: "e-cold-synthetic", QuoteRef: evAgent.QuoteRef, Source: evAgent.Source,
			Ref: evAgent.Ref, Day: day, N: evAgent.N, Verdict: store.EvidenceUnverified,
			Reason: "synthetic_test", Expect: &oldAttr,
		},
		{
			EntryID: "e-cold-synthetic", QuoteRef: evChat.QuoteRef, Source: evChat.Source,
			Ref: evChat.Ref, Day: day, N: evChat.N, Verdict: store.EvidenceUnverified,
			Reason: "synthetic_test", Expect: &oldAttr,
		},
	}
	var input []byte
	// The real operation receives both former batches as one combined input.
	for _, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		input = append(input, encoded...)
		input = append(input, '\n')
	}
	inputPath := filepath.Join(parent, "combined-input.jsonl")
	if err := os.WriteFile(inputPath, input, 0o600); err != nil {
		t.Fatal(err)
	}
	return &stagedBackfillFixture{
		parent: parent, stateDir: stateDir, backupRoot: filepath.Join(parent, "backup"),
		inputPath: inputPath, before: snapshotStateTree(t, stateDir),
	}
}

func snapshotStateTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if filepath.ToSlash(rel) == serveLockFile {
			return nil
		}
		sum, err := evidenceFileSHA256(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = sum
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertStateTreeUnchanged(t *testing.T, root string, want map[string]string) {
	t.Helper()
	got := snapshotStateTree(t, root)
	if len(got) != len(want) {
		t.Fatalf("state file count changed: got %d want %d", len(got), len(want))
	}
	for rel, sum := range want {
		if got[rel] != sum {
			t.Fatalf("state file changed: %s", rel)
		}
	}
}

func (f *stagedBackfillFixture) run(t *testing.T) {
	t.Helper()
	_, err := RunEvidenceBackfillCLI(EvidenceBackfillCLIOptions{
		StateDir: f.stateDir, InputPath: f.inputPath, BackupRoot: f.backupRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEvidenceBackfillStagedColdApplyAndExactRestore(t *testing.T) {
	f := newStagedBackfillFixture(t)
	f.run(t)

	st, err := store.OpenWithOptions(f.stateDir, store.OpenOptions{LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	releaseCold, err := st.AcquireCold()
	if err != nil {
		t.Fatal(err)
	}
	e := st.S.Entries["e-cold-synthetic"]
	if e == nil || e.Claims == nil || len(e.Claims.G) != 1 || len(e.Claims.G[0].P) != 1 {
		_ = st.Close()
		t.Fatalf("cold entry claims missing after apply: %+v", e)
	}
	if got := e.Claims.G[0].P[0].Ow; got != -1 {
		_ = st.Close()
		t.Fatalf("cold legacy coordinate Ow=%d, want -1", got)
	}
	d := st.S.Digests["chats/synthetic@2026-08-01"]
	if d == nil || len(d.Points) != 1 || len(d.Items) != 1 || d.Points[0].Text != "synthetic digest point" {
		releaseCold()
		_ = st.Close()
		t.Fatalf("cold digest body lost after apply: %+v", d)
	}
	releaseCold()
	if err := st.ColdErr(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	applied := snapshotStateTree(t, f.stateDir)
	rep, err := RunEvidenceBackfillCLI(EvidenceBackfillCLIOptions{
		StateDir: f.stateDir, InputPath: f.inputPath, BackupRoot: f.backupRoot + "-already-target",
	})
	if err != nil {
		t.Fatalf("already-target rerun: %v", err)
	}
	if rep.Changed != 0 || !rep.AlreadyTarget {
		t.Fatalf("already-target rerun report: %+v", rep)
	}
	assertStateTreeUnchanged(t, f.stateDir, applied)
	if _, err := os.Stat(f.backupRoot + "-already-target"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("already-target backup root was not removed: %v", err)
	}

	if err := restoreEvidenceBackup(f.stateDir, f.backupRoot, false); err != nil {
		t.Fatal(err)
	}
	assertStateTreeUnchanged(t, f.stateDir, f.before)
}

func TestEvidenceBackfillStagedLedgerFailureLeavesOriginalUntouched(t *testing.T) {
	f := newStagedBackfillFixture(t)
	oldSave := saveLedgerForEvidenceBackfill
	saveLedgerForEvidenceBackfill = func(_ string, _ *ledger.State) error {
		return errors.New("injected ledger save failure")
	}
	t.Cleanup(func() { saveLedgerForEvidenceBackfill = oldSave })

	if _, err := RunEvidenceBackfillCLI(EvidenceBackfillCLIOptions{
		StateDir: f.stateDir, InputPath: f.inputPath, BackupRoot: f.backupRoot,
	}); err == nil {
		t.Fatal("apply succeeded despite ledger failure")
	}
	assertStateTreeUnchanged(t, f.stateDir, f.before)
}

func TestEvidenceBackfillStagedSwapFailureLeavesOriginalUntouched(t *testing.T) {
	f := newStagedBackfillFixture(t)
	oldRename := renameStateDirectories
	calls := 0
	renameStateDirectories = func(oldpath, newpath string) error {
		calls++
		if calls == 2 {
			return errors.New("injected incoming rename failure")
		}
		return os.Rename(oldpath, newpath)
	}
	t.Cleanup(func() { renameStateDirectories = oldRename })

	if _, err := RunEvidenceBackfillCLI(EvidenceBackfillCLIOptions{
		StateDir: f.stateDir, InputPath: f.inputPath, BackupRoot: f.backupRoot,
	}); err == nil {
		t.Fatal("apply succeeded despite swap failure")
	}
	assertStateTreeUnchanged(t, f.stateDir, f.before)
}
