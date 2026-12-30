package store

import (
	"context"
	"errors"
	"testing"
)

type readSecretProvider struct {
	exists bool
	value  string
	getErr error
	gets   int
	puts   int
}

func (p *readSecretProvider) Get(_ context.Context, _ string) (bool, string, error) {
	p.gets++
	if p.getErr != nil {
		return false, "", p.getErr
	}
	return p.exists, p.value, nil
}

func (p *readSecretProvider) PutIfAbsent(_ context.Context, _, _ string) (bool, error) {
	p.puts++
	return true, nil
}

func TestReadKeyRingNeverProvisions(t *testing.T) {
	provider := &readSecretProvider{}
	kr, found, err := ReadKeyRing(context.Background(), provider, "")
	if err != nil || found || kr != nil {
		t.Fatalf("expected absent key without error, got kr=%v found=%v err=%v", kr, found, err)
	}
	if provider.gets != 1 || provider.puts != 0 {
		t.Fatalf("ReadKeyRing must only read: gets=%d puts=%d", provider.gets, provider.puts)
	}

	provider.getErr = errors.New("hub unavailable")
	kr, found, err = ReadKeyRing(context.Background(), provider, "")
	if err == nil || found || kr != nil {
		t.Fatalf("read error must be reported distinctly, got kr=%v found=%v err=%v", kr, found, err)
	}
	if provider.puts != 0 {
		t.Fatal("a failed read must not provision a key")
	}

	provider.getErr = nil
	provider.exists = true
	provider.value = testHexKey
	kr, found, err = ReadKeyRing(context.Background(), provider, "")
	if err != nil || !found || kr == nil {
		t.Fatalf("existing key should load: kr=%v found=%v err=%v", kr, found, err)
	}
	if provider.puts != 0 {
		t.Fatal("existing key must not be replaced")
	}
}

func TestReadKeyRingFallbackPrecedence(t *testing.T) {
	provider := &readSecretProvider{exists: true, value: testOtherHexKey}
	kr, found, err := ReadKeyRing(context.Background(), provider, testHexKey)
	if err != nil || !found || kr == nil {
		t.Fatalf("manual key should be used: %v %v %v", kr, found, err)
	}
	if provider.gets != 0 {
		t.Fatalf("valid manual key must skip the hub read, gets=%d", provider.gets)
	}
	pt, err := kr.Seal("hello")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewKeyRing(testOtherHexKey)
	if _, err := other.Open(pt); err == nil {
		t.Fatal("manual key must take precedence over the hub key")
	}
}

func TestExplicitDeleteRemovesOnlyClickedLockedRecord(t *testing.T) {
	dir := t.TempDir()
	kr, err := NewKeyRing(testHexKey)
	if err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b1", "b2"} {
		if _, err := st.UpsertBot(BotConfig{ID: id, Name: id, AppID: "cli_" + id, AppSecret: "secret-" + id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SaveRegistration(PendingRegistration{
		BotID: "b2", DeviceCode: "device-code", AppSecret: "reg-secret", Status: RegStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveCalendarAuth(PendingCalendarAuth{
		BotID: "b2", DeviceCode: "cal-device-code", Status: CalAuthStatusPending,
	}); err != nil {
		t.Fatal(err)
	}

	locked, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !locked.HasLockedCiphertext() {
		t.Fatal("expected locked state without a keyring")
	}
	b2Before, _ := locked.GetBot("b2")
	b2Secret := b2Before.AppSecret

	// The UI gates this with a confirmation dialog; the store performs the
	// owner's explicit deletion of exactly the clicked bot.
	if deleted, err := locked.DeleteBot("b1"); err != nil || !deleted {
		t.Fatalf("explicit confirmed delete of a locked bot should succeed: deleted=%v err=%v", deleted, err)
	}
	if _, ok := locked.GetBot("b1"); ok {
		t.Fatal("b1 should be removed")
	}
	b2After, ok := locked.GetBot("b2")
	if !ok || b2After.AppSecret != b2Secret || !IsSealed(b2After.AppSecret) {
		t.Fatalf("other bot ciphertext must stay byte-identical and locked: %+v", b2After)
	}

	// Standalone pending records can also be cancelled explicitly.
	if deleted, err := locked.DeleteRegistration("b2"); err != nil || !deleted {
		t.Fatalf("explicit registration cancel should succeed: %v %v", deleted, err)
	}
	if deleted, err := locked.DeleteCalendarAuth("b2"); err != nil || !deleted {
		t.Fatalf("explicit calendar auth cancel should succeed: %v %v", deleted, err)
	}
}

func TestUnlockedBotCanStillBeDeleted(t *testing.T) {
	dir := t.TempDir()
	kr, _ := NewKeyRing(testHexKey)
	st, _ := Open(dir)
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(BotConfig{ID: "b1", Name: "One", AppSecret: "secret"}); err != nil {
		t.Fatal(err)
	}
	if deleted, err := st.DeleteBot("b1"); err != nil || !deleted {
		t.Fatalf("unlocked bot should be deletable: deleted=%v err=%v", deleted, err)
	}
}
