package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testHexKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestSealedCredentialsNeverTouchDiskInPlaintext(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Refuses persisting plaintext secret without a KeyRing.
	if _, err := st.UpsertBot(BotConfig{
		ID:        "b1",
		AppID:     "cli_1",
		AppSecret: "plaintext_secret_must_never_be_written",
	}); err == nil {
		t.Fatal("expected refusal when saving secret without KeyRing")
	}

	kr, err := NewKeyRing(testHexKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}

	if _, err := st.UpsertBot(BotConfig{
		ID:        "b1",
		Name:      "Bot One",
		AppID:     "cli_1",
		AppSecret: "my_super_secret_app_secret",
		Meeting: MeetingConfig{
			CalendarUserToken: "my_super_secret_user_token",
		},
	}); err != nil {
		t.Fatalf("UpsertBot with KeyRing failed: %v", err)
	}

	// Inspect raw state.json on disk: neither secret may appear in plaintext.
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "my_super_secret_app_secret") || strings.Contains(string(raw), "my_super_secret_user_token") {
		t.Fatalf("plaintext secret leaked to disk: %s", raw)
	}
	if !strings.Contains(string(raw), sealedPrefix) {
		t.Fatalf("expected sealed:v1: ciphertext in state.json: %s", raw)
	}

	// Reopen from disk and unlock with the same KeyRing -> original values restored.
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st2.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	got, ok := st2.GetBot("b1")
	if !ok {
		t.Fatal("bot b1 not found after reload")
	}
	if got.AppSecret != "my_super_secret_app_secret" || got.Meeting.CalendarUserToken != "my_super_secret_user_token" {
		t.Fatalf("decrypted secrets mismatch: %+v", got)
	}
}
