package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extmgr/mailport"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// The fixture uses pre-migration database and secret.key formats directly.
// Opening a manager or disabling mail may not rewrite a single ciphertext.
func TestMailAccountsAcrossKeyRotationAndRestart(t *testing.T) {
	ctx := t.Context()
	factory := needsMailModule(t)
	db := storagePostgres(t)
	dir := t.TempDir()
	key := filepath.Join(dir, "secret.key")
	old := secretkey.New(key)
	seal := func(plain string) string {
		v, err := old.Seal(plain)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	const oauth = `{"provider":"microsoft","client_id":"fixture","refresh_token":"old-outlook-grant"}`
	rows := []mailwire.AccountRow{
		{ID: "one", Email: "one@example.com", Data: json.RawMessage(`{"id":"one","email":"one@example.com","username":"one","provider":"imap","auth":"password"}`), PasswordEnc: seal("old-password")},
		{ID: "two", Email: "two@example.com", Data: json.RawMessage(`{"id":"two","email":"two@example.com","username":"two","provider":"outlook","auth":"oauth2","status":"ok"}`), OAuthEnc: seal(oauth)},
	}
	if err := db.ReplaceMailAccounts(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if err := db.PutSetting(ctx, mailwire.MicrosoftClientSetting, map[string]string{"enc": seal("fixture-client")}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.ReplaceMailAccounts(context.Background(), nil); err != nil {
			t.Error(err)
		}
		if err := db.PutSetting(context.Background(), mailwire.MicrosoftClientSetting, map[string]string{}); err != nil {
			t.Error(err)
		}
	})
	read := func() map[string]mailwire.AccountRow {
		got, err := db.MailAccounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := make(map[string]mailwire.AccountRow)
		for _, r := range got {
			out[r.ID] = r
		}
		return out
	}
	before := read()
	prev, err := secretkey.ReadKey(key)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(secretkey.PrevPath(key), prev); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(key, fresh); err != nil {
		t.Fatal(err)
	}
	if _, err := secretkey.New(key).Open(rows[0].PasswordEnc); err == nil {
		t.Fatal("fixture did not require a fallback key")
	}
	open := func() mailwire.Service {
		s, err := factory(mailwire.Config{DataDir: dir, SecretKey: key, Store: db})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.(io.Closer).Close() })
		return s
	}
	s := open()
	accounts, err := s.ListAccounts()
	if err != nil || len(accounts) != 2 {
		t.Fatalf("load accounts: %v", err)
	}
	for _, a := range accounts {
		if a.Status != "ok" || a.Password != "" || a.OAuth != nil {
			t.Fatal("public account includes credentials or lost its default status")
		}
	}
	for _, tc := range []struct{ id, want, absent string }{{"one", "old-password", "old-outlook-grant"}, {"two", "old-outlook-grant", "old-password"}} {
		data, err := s.ExportAccount(tc.id)
		if err != nil || !strings.Contains(string(data), tc.want) || strings.Contains(string(data), tc.absent) {
			t.Fatal("legacy grant did not round trip under its own account")
		}
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/oauth/microsoft/config", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"client_id":"fixture-client"`) {
		t.Fatal("Microsoft setting did not open with fallback key")
	}
	s.(io.Closer).Close()
	if _, err := s.ExportAccount("one"); err == nil {
		t.Fatal("closed service still exposed credentials")
	}
	if mailport.Factory(moduleswitch.Off("mail")) != nil || !reflect.DeepEqual(before, read()) {
		t.Fatal("disabled module available or original rows rewritten")
	}
	restored := open()
	if err := restored.DeleteAccount("one"); err != nil {
		t.Fatal(err)
	}
	after := read()
	if len(after) != 1 || after["two"].PasswordEnc != "" {
		t.Fatal("delete did not isolate the surviving account")
	}
	if got, err := secretkey.New(key).Open(after["two"].OAuthEnc); err != nil || got != oauth {
		t.Fatal("normal write did not use the current key and historical OAuth JSON")
	}
	restored.(io.Closer).Close()
	again := open()
	if list, err := again.ListAccounts(); err != nil || len(list) != 1 || list[0].ID != "two" {
		t.Fatal("deleted login revived after restart")
	}
	if err := again.DeleteAccount("two"); err != nil {
		t.Fatal(err)
	}
	again.(io.Closer).Close()
	if list, err := open().ListAccounts(); err != nil || len(list) != 0 {
		t.Fatal("deleted OAuth grant revived after restart")
	}
}
