package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacySessionsImportedAndArchived(t *testing.T) {
	const source = `{"sessions":{"s":{"launcher":"claude","model":"original"}}}`
	n := startNodeWithPrep(t, nil, nil, func(dataDir string) {
		if err := os.WriteFile(filepath.Join(dataDir, "sessions.json"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	n.until("legacy state.put", func() bool {
		return len(n.events("state.put")) == 1
	})

	events := n.events("state.put")
	var event struct {
		SessionID string `json:"session_id"`
		State     struct {
			Launcher string `json:"launcher"`
			Model    string `json:"model"`
		} `json:"state"`
	}
	if err := json.Unmarshal([]byte(events[0]), &event); err != nil {
		t.Fatal(err)
	}
	if event.SessionID != "s" || event.State.Launcher != "claude" || event.State.Model != "original" {
		t.Fatalf("legacy event = %+v", event)
	}

	home := os.Getenv("HOME")
	if _, err := os.Stat(filepath.Join(home, ".persona", "sessions.json")); !os.IsNotExist(err) {
		t.Fatalf("original legacy file remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".persona", "sessions.json.migrated")); err != nil {
		t.Fatalf("migrated legacy file missing: %v", err)
	}
}
