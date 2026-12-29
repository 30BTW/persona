package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type blockingKeyHost struct {
	mu      sync.Mutex
	key     string
	block   bool
	entered chan struct{}
	release chan struct{}
}

func (h *blockingKeyHost) start(t *testing.T, dir string, clock func() time.Time) *vaultApp {
	t.Helper()
	app := newVaultApp()
	if clock != nil {
		app.now = clock
	}
	p := programWithApp(app)
	initialize := p.Init
	var initParams *ext.Init
	var hub *ext.Hub
	p.Init = func(_ context.Context, i *ext.Init, client *ext.Hub) (map[string]any, error) {
		initParams, hub = i, client
		return nil, nil
	}
	host := exttest.StartWith(t, manifest, exttest.Serve(t, p), func(in *wire.InitializeParams) {
		in.Extension.DataDir = dir
		in.Secrets = map[string]string{}
	})
	host.Answer("secrets.get", func(raw json.RawMessage) (any, error) {
		h.mu.Lock()
		block := h.block
		entered := h.entered
		release := h.release
		key := h.key
		h.mu.Unlock()
		if block {
			if entered != nil {
				select {
				case entered <- struct{}{}:
				default:
				}
			}
			if release != nil {
				<-release
			}
		}
		h.mu.Lock()
		key = h.key
		h.mu.Unlock()
		return wire.SecretsGetResult{Exists: key != "", Value: key}, nil
	})
	host.Answer("secrets.put", func(raw json.RawMessage) (any, error) {
		var params wire.SecretsPutParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		h.mu.Lock()
		created := h.key == ""
		if created {
			h.key = params.Value
		}
		h.mu.Unlock()
		return wire.SecretsPutResult{Created: created, UpdatedAt: time.Now().UTC()}, nil
	})
	if _, err := initialize(t.Context(), initParams, hub); err != nil {
		t.Fatal(err)
	}
	open, _ := app.snapshot()
	if open.status != vaultReady || open.service == nil {
		t.Fatalf("expected vaultReady after init, got %v", open.status)
	}
	if _, err := open.service.Save(vault.ActorOwnerUI, 0, vault.Change{
		Subject: &vault.Subject{ID: "self", Kind: vault.Person, Title: "Test"},
	}); err != nil {
		t.Fatal(err)
	}
	return app
}

func (h *blockingKeyHost) armBlock() (entered, release chan struct{}) {
	entered = make(chan struct{}, 1)
	release = make(chan struct{})
	h.mu.Lock()
	h.block = true
	h.entered = entered
	h.release = release
	h.mu.Unlock()
	return entered, release
}

func (h *blockingKeyHost) disarm() {
	h.mu.Lock()
	h.block = false
	h.entered = nil
	h.release = nil
	h.mu.Unlock()
}

// TestDisablePassphraseDoesNotHoldMutexAcrossHubSecretsRPC verifies that
// disablePassphrase releases app.mu before calling resolveKey (Hub Secrets RPC)
// so concurrent snapshot/lockNow calls do not block, and re-verifies vault lock
// and idle-timeout state after the RPC returns.
func TestDisablePassphraseDoesNotHoldMutexAcrossHubSecretsRPC(t *testing.T) {
	const pass = "test-disable-concurrency-pass"

	t.Run("snapshot_completes_while_secrets_rpc_inflight", func(t *testing.T) {
		dir := t.TempDir()
		h := &blockingKeyHost{key: testVaultKey}
		app := h.start(t, dir, nil)
		if err := app.enablePassphrase(pass); err != nil {
			t.Fatal(err)
		}

		entered, release := h.armBlock()
		done := make(chan error, 1)
		go func() {
			done <- app.disablePassphrase(t.Context(), pass)
		}()

		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("disablePassphrase never reached secrets.get RPC")
		}

		snapDone := make(chan openResult, 1)
		go func() {
			st, _ := app.snapshot()
			snapDone <- st
		}()

		select {
		case st := <-snapDone:
			if st.status != vaultReady {
				close(release)
				t.Fatalf("snapshot status while RPC in flight = %v, want vaultReady", st.status)
			}
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("app.snapshot deadlocked waiting for app.mu held across Hub secrets.get RPC")
		}

		close(release)
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("disablePassphrase failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("disablePassphrase did not finish after RPC release")
		}

		after, _ := app.snapshot()
		if after.status != vaultReady || after.store.KeyMode() != store.KeyModeVaultKey {
			t.Fatalf("after disablePassphrase: status=%v mode=%v, want ready/vault_key", after.status, after.store.KeyMode())
		}
	})

	t.Run("lock_now_during_secrets_rpc_fences_disable", func(t *testing.T) {
		dir := t.TempDir()
		h := &blockingKeyHost{key: testVaultKey}
		app := h.start(t, dir, nil)
		if err := app.enablePassphrase(pass); err != nil {
			t.Fatal(err)
		}

		entered, release := h.armBlock()
		done := make(chan error, 1)
		go func() {
			done <- app.disablePassphrase(t.Context(), pass)
		}()

		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("disablePassphrase never reached secrets.get RPC")
		}

		lockDone := make(chan bool, 1)
		go func() {
			lockDone <- app.lockNow()
		}()

		select {
		case locked := <-lockDone:
			if !locked {
				close(release)
				t.Fatal("lockNow returned false while vault was unlocked")
			}
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("app.lockNow deadlocked waiting for app.mu held across Hub secrets.get RPC")
		}

		close(release)
		err := <-done
		if !errors.Is(err, store.ErrLocked) {
			t.Fatalf("disablePassphrase after concurrent lockNow = %v, want store.ErrLocked", err)
		}
		after, _ := app.snapshot()
		if after.status != vaultLockedPassphrase || !after.store.IsLocked() || after.store.KeyMode() != store.KeyModePassphrase {
			t.Fatalf("vault state corrupted after fenced disable: status=%v locked=%v mode=%v",
				after.status, after.store.IsLocked(), after.store.KeyMode())
		}
	})

	t.Run("idle_timeout_during_secrets_rpc_fences_disable", func(t *testing.T) {
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		dir := t.TempDir()
		h := &blockingKeyHost{key: testVaultKey}
		app := h.start(t, dir, clock)
		if err := app.enablePassphrase(pass); err != nil {
			t.Fatal(err)
		}

		entered, release := h.armBlock()
		done := make(chan error, 1)
		go func() {
			done <- app.disablePassphrase(t.Context(), pass)
		}()

		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("disablePassphrase never reached secrets.get RPC")
		}

		clockMu.Lock()
		now = now.Add(idleLockTimeout + time.Minute)
		clockMu.Unlock()

		close(release)
		err := <-done
		if !errors.Is(err, store.ErrLocked) {
			t.Fatalf("disablePassphrase after idle expiry during RPC = %v, want store.ErrLocked", err)
		}
		if !app.wasAutoLocked() {
			t.Fatal("expected vault to record auto-lock when idle timeout elapsed during RPC")
		}
		after, _ := app.snapshot()
		if after.status != vaultLockedPassphrase || after.store.KeyMode() != store.KeyModePassphrase {
			t.Fatalf("expected locked passphrase vault after idle expiry, got status=%v mode=%v", after.status, after.store.KeyMode())
		}
	})
}

// TestDisablePassphraseInterleavingProperty tests randomized interleavings
// (snapshot, lockNow, idle expiry, reload, or no interruption) while the
// Hub Secrets RPC is in flight across bounded seeds.
func TestDisablePassphraseInterleavingProperty(t *testing.T) {
	const pass = "test-prop-passphrase"
	const seeds = 6

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x42424242))
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		dir := t.TempDir()
		h := &blockingKeyHost{key: testVaultKey}
		app := h.start(t, dir, clock)
		if err := app.enablePassphrase(pass); err != nil {
			t.Fatalf("seed %d enablePassphrase: %v", seed, err)
		}

		// Force coverage of every interleaving class across the bounded seeds.
		interleaving := int(seed-1) % 4
		if seed > 4 {
			interleaving = rng.IntN(4)
		}

		entered, release := h.armBlock()
		done := make(chan error, 1)
		go func() {
			done <- app.disablePassphrase(t.Context(), pass)
		}()

		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatalf("seed %d: secrets.get not entered", seed)
		}

		wantLocked := false
		switch interleaving {
		case 0: // concurrent snapshot only -> disable must succeed
			st, _ := app.snapshot()
			if st.status != vaultReady {
				close(release)
				t.Fatalf("seed %d: snapshot status = %v, want vaultReady", seed, st.status)
			}
		case 1: // concurrent lockNow -> disable must fail with ErrLocked
			if !app.lockNow() {
				close(release)
				t.Fatalf("seed %d: lockNow failed", seed)
			}
			wantLocked = true
		case 2: // idle timeout expires while RPC in flight -> disable must fail with ErrLocked
			clockMu.Lock()
			now = now.Add(idleLockTimeout + time.Second)
			clockMu.Unlock()
			wantLocked = true
		case 3: // reload replaces store while RPC in flight -> disable must fail with ErrLocked
			h.disarm()
			app.reload(t.Context())
			wantLocked = true
		}

		close(release)
		err := <-done
		if wantLocked {
			if !errors.Is(err, store.ErrLocked) {
				t.Fatalf("seed %d (op=%d): err = %v, want ErrLocked", seed, interleaving, err)
			}
			st, _ := app.snapshot()
			if st.status != vaultLockedPassphrase || st.store.KeyMode() != store.KeyModePassphrase {
				t.Fatalf("seed %d (op=%d): state = %v/%v, want locked passphrase", seed, interleaving, st.status, st.store.KeyMode())
			}
		} else {
			if err != nil {
				t.Fatalf("seed %d (op=%d): err = %v, want nil", seed, interleaving, err)
			}
			st, _ := app.snapshot()
			if st.status != vaultReady || st.store.KeyMode() != store.KeyModeVaultKey {
				t.Fatalf("seed %d (op=%d): state = %v/%v, want ready vault_key", seed, interleaving, st.status, st.store.KeyMode())
			}
		}
	}
}
