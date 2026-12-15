package mail

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	portable "github.com/nwverse/persona/server/extensions/mail"
)

func TestEncryptedStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	recs := newMemRecords()
	s, err := New(dir, recs)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.(*Service).Close()

	// The key file must be created with 0600.
	info, err := os.Stat(filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatalf("stat secret.key: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("secret.key mode = %o, want 600", got)
	}
	if info.Size() != 32 {
		t.Fatalf("secret.key size = %d, want 32", info.Size())
	}

	a := &portable.MailAccount{
		ID:       "acc_1",
		Name:     "Gmail",
		Email:    "me@gmail.com",
		Provider: portable.ProviderGmail,
		Auth:     portable.AuthPassword,
		Username: "me@gmail.com",
		Password: "hunter2-中文",
		IMAPHost: "imap.gmail.com", IMAPPort: 993,
		SMTPHost: "smtp.gmail.com", SMTPPort: 465, SMTPSecurity: "tls",
		Status: "ok",
	}
	transfer, _ := portable.EncodeTransfer(*a)
	if _, err := s.ImportAccount(transfer); err != nil {
		t.Fatalf("save: %v", err)
	}

	// What reaches the database must not contain the secrets in clear text.
	raw := recs.dump()
	for _, secret := range []string{"hunter2"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("stored rows leak %q: %s", secret, raw)
		}
	}

	// Reload through a fresh Service: secrets must decrypt back.
	s2, err := New(dir, recs)
	if err != nil {
		t.Fatalf("New again: %v", err)
	}
	defer s2.(*Service).Close()
	data, err := s2.ExportAccount("acc_1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := portable.DecodeTransfer(data)
	if err != nil {
		t.Fatalf("account: %v", err)
	}
	if got.Password != a.Password {
		t.Fatalf("password = %q, want %q", got.Password, a.Password)
	}

	// Public views never expose secrets.
	pub := portable.PublicAccount(got)
	if pub.Password != "" {
		t.Fatalf("public() leaked secrets: %+v", pub)
	}
	b, err := json.Marshal(pub)
	if err != nil {
		t.Fatalf("marshal public: %v", err)
	}
	if strings.Contains(string(b), `"password":`) || strings.Contains(string(b), `"oauth":`) {
		t.Fatalf("public JSON contains secret fields: %s", b)
	}
}

func TestStoreRejectsBadKey(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "secret.key"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(dir, filepath.Join(dir, "secret.key"), newMemRecords()); err == nil {
		t.Fatal("openStore accepted a 5-byte key")
	}
}

// The key in a directory not made yet (the built-in manager's own) is made with it.
func TestStoreKeyInANewDirectory(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "managers", "assistant", "secret.key")
	if _, err := openStore(dir, keyPath, newMemRecords()); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(keyPath); err != nil || fi.Size() != 32 {
		t.Fatalf("key %v %v", fi, err)
	}
}
