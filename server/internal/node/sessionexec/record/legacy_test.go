package record

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadLegacySessionsQuarantinesCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	if err := os.WriteFile(path, []byte(`{invalid-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs []string
	rows := readLegacySessions[struct {
		Launcher string `json:"launcher"`
		Model    string `json:"model"`
	}](path, func(format string, args ...any) {
		logs = append(logs, format)
	})
	if len(rows) != 0 {
		t.Fatalf("corrupt rows = %+v, want empty", rows)
	}
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Fatalf("corrupt file was not quarantined: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("original file still exists: %v", err)
	}
	if len(logs) == 0 {
		t.Fatal("corrupt legacy file was not logged")
	}
}

func TestImportLegacySessionsArchivesOnlyAfterAllSends(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	if err := os.WriteFile(path, []byte(`{"sessions":{"s":{"launcher":"claude","model":"original"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var merged []string
	sent := map[string]bool{}
	rows, ok := importLegacySessions(path, func(id string, row struct {
		Launcher string `json:"launcher"`
		Model    string `json:"model"`
	}) error {
		sent[id] = true
		return nil
	}, func(rows map[string]struct {
		Launcher string `json:"launcher"`
		Model    string `json:"model"`
	}) {
		for id := range rows {
			merged = append(merged, id)
		}
	}, nil)
	if rows != 1 || !ok || !sent["s"] || len(merged) != 1 {
		t.Fatalf("rows=%d allSent=%v sent=%v merged=%v", rows, ok, sent, merged)
	}
	if _, err := os.Stat(path + ".migrated"); err != nil {
		t.Fatalf("migrated archive missing: %v", err)
	}

	// A failed send keeps the original file and still merges the rows.
	if err := os.WriteFile(path, []byte(`{"sessions":{"s2":{"launcher":"claude"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, ok = importLegacySessions(path, func(string, struct {
		Launcher string `json:"launcher"`
	}) error {
		return os.ErrInvalid
	}, func(map[string]struct {
		Launcher string `json:"launcher"`
	}) {
	}, nil)
	if ok {
		t.Fatal("failed send reported success")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("failed migration must keep the source: %v", err)
	}
}
