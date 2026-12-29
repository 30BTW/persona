package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestTouchActivityAndChangePassphraseEnforceIdleTimeout(t *testing.T) {
	const (
		pass    = "session-timeout-pass-1"
		newPass = "session-timeout-pass-2"
	)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	app := newVaultApp()
	app.now = func() time.Time { return now }
	app.configure(t.Context(), t.TempDir(), testVaultKey, "en", nil)

	open, _ := app.snapshot()
	if _, err := open.service.Save(vault.ActorOwnerUI, 0, vault.Change{
		Subject: &vault.Subject{ID: "subj_self", Kind: vault.Person, Title: "Myself"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.enablePassphrase(pass); err != nil {
		t.Fatal(err)
	}

	// Capture an open handle right before idle expiry, then advance past idleLockTimeout.
	openBeforeExpiry, _ := app.snapshot()
	if openBeforeExpiry.status != vaultReady {
		t.Fatalf("status before expiry = %v, want vaultReady", openBeforeExpiry.status)
	}
	now = now.Add(idleLockTimeout + time.Second)

	// touchActivity must NOT revive an expired session; it must auto-lock and return false.
	if app.touchActivity(openBeforeExpiry) {
		t.Fatal("touchActivity revived an expired passphrase session")
	}
	if !app.wasAutoLocked() {
		t.Fatal("touchActivity expiry did not mark autoLocked")
	}
	after, _ := app.snapshot()
	if after.status != vaultLockedPassphrase || !after.store.IsLocked() {
		t.Fatalf("after expired touchActivity: status=%v locked=%v", after.status, after.store.IsLocked())
	}

	// Unlock again, let the session expire, and verify changePassphrase fails closed with ErrLocked.
	if _, err := app.unlock(pass); err != nil {
		t.Fatal(err)
	}
	now = now.Add(idleLockTimeout + time.Second)
	if err := app.changePassphrase(pass, newPass); !errors.Is(err, store.ErrLocked) {
		t.Fatalf("expired changePassphrase = %v, want store.ErrLocked", err)
	}
	if !app.wasAutoLocked() {
		t.Fatal("expired changePassphrase did not record autoLocked")
	}
	if _, err := app.unlock(newPass); err == nil {
		t.Fatal("expired changePassphrase rotated the passphrase despite timeout")
	}
	if _, err := app.unlock(pass); err != nil {
		t.Fatalf("original passphrase should still unlock after rejected change: %v", err)
	}

	// Also verify touchActivity rejects a zero/empty openResult.
	if app.touchActivity(openResult{}) {
		t.Fatal("touchActivity accepted an empty openResult")
	}
}

func TestReloadReleasesMutexAcrossHubSecretsRPCAndFencesStaleReload(t *testing.T) {
	dir := t.TempDir()
	h := &blockingKeyHost{key: testVaultKey}
	app := h.start(t, dir, nil)

	entered, release := h.armBlock()
	reloadDone := make(chan openResult, 1)
	go func() {
		reloadDone <- app.reload(t.Context())
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("reload never reached Hub secrets.get RPC")
	}

	// Concurrent snapshot must complete without deadlocking on app.mu.
	snapDone := make(chan openResult, 1)
	go func() {
		st, _ := app.snapshot()
		snapDone <- st
	}()
	select {
	case <-snapDone:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("app.snapshot deadlocked while reload held app.mu across Hub secrets.get RPC")
	}

	// A newer configure advances app.gen; the stale reload finishing later must be fenced out.
	h.disarm()
	newDir := t.TempDir()
	app.configure(t.Context(), newDir, testVaultKey, "en", nil)
	newer, _ := app.snapshot()
	if newer.status != vaultReady || newer.store == nil {
		close(release)
		t.Fatalf("newer configure status = %v, want vaultReady", newer.status)
	}

	close(release)
	select {
	case <-reloadDone:
	case <-time.After(5 * time.Second):
		t.Fatal("stale reload did not finish")
	}

	final, _ := app.snapshot()
	if final.store != newer.store || final.store.IsLocked() {
		t.Fatal("stale reload overwrote or locked the newer configured vault")
	}
}

func TestPreCanceledContextFailsClosedAcrossEntrypoints(t *testing.T) {
	const pass = "canceled-ctx-passphrase"
	app := testBundle(t, seedSampleVault(t))
	open, _ := app.snapshot()
	initial, err := open.service.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := open.service.PrepareDraft(vault.Record{
		ID:     "rec_phone",
		Fields: map[string]string{"phone": "13900001111"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.enablePassphrase(pass); err != nil {
		t.Fatal(err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := app.bundleQuery(canceled, &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "overview", Params: json.RawMessage(`{}`)}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled bundleQuery = %v, want context.Canceled", err)
	}
	if _, err := app.bundleAction(canceled, &ext.UIRequest{UIParams: wire.UIParams{Action: "lock", Params: json.RawMessage(`{}`)}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled bundleAction = %v, want context.Canceled", err)
	}
	if _, err := app.render(canceled, &ext.UIRequest{UIParams: wire.UIParams{ViewerDeviceID: testDeviceID}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled render = %v, want context.Canceled", err)
	}
	if _, err := app.action(canceled, &ext.UIRequest{UIParams: wire.UIParams{Action: "lock_now", ViewerDeviceID: testDeviceID}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled action = %v, want context.Canceled", err)
	}
	if _, err := app.callTool(canceled, json.RawMessage(`{"contribution":"personalprofile_lookup","args":{"my_card":true}}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled callTool = %v, want context.Canceled", err)
	}
	describeRaw := fmt.Sprintf(`{"contribution":"personalprofile_commit_draft","args":{"draft_id":%q,"expected_version":%d}}`, draft.DraftID, initial.Version)
	if _, err := app.describeDraft(canceled, json.RawMessage(describeRaw)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled describeDraft = %v, want context.Canceled", err)
	}
	plaintextDo := `{"contribution":"personalprofile_request_plaintext","request_id":"req_canceled_pt","args":{"record_id":"rec_phone","fields":["phone"]}}`
	if _, err := app.commitDraft(canceled, json.RawMessage(plaintextDo)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled commitDraft(plaintext) = %v, want context.Canceled", err)
	}
	if err := app.disablePassphrase(canceled, pass); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled disablePassphrase = %v, want context.Canceled (must not misreport needs_key)", err)
	}

	// Vault must remain unlocked and unmutated, and req_canceled_pt must not have been consumed.
	after, _ := app.snapshot()
	if after.status != vaultReady || after.store.KeyMode() != store.KeyModePassphrase {
		t.Fatalf("canceled calls mutated vault state: status=%v mode=%v", after.status, after.store.KeyMode())
	}
	if _, err := app.commitDraft(t.Context(), json.RawMessage(plaintextDo)); err != nil {
		t.Fatalf("request_id was consumed by canceled call: %v", err)
	}
}

func TestKeyRotationClearsPendingDrafts(t *testing.T) {
	const (
		pass1 = "rotate-clear-pass-1"
		pass2 = "rotate-clear-pass-2"
	)
	app := testBundle(t, seedSampleVault(t))
	open, _ := app.snapshot()
	draft1, err := open.service.PrepareDraft(vault.Record{ID: "rec_phone", Fields: map[string]string{"phone": "13911112222"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.enablePassphrase(pass1); err != nil {
		t.Fatal(err)
	}
	if _, err := open.service.ValidateDraft(draft1.DraftID, draft1.ExpectedVersion+1); !errors.Is(err, vault.ErrInvalid) {
		t.Fatalf("draft survived enablePassphrase: %v", err)
	}

	draft2, err := open.service.PrepareDraft(vault.Record{ID: "rec_phone", Fields: map[string]string{"phone": "13911113333"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.changePassphrase(pass1, pass2); err != nil {
		t.Fatal(err)
	}
	if _, err := open.service.ValidateDraft(draft2.DraftID, draft2.ExpectedVersion+1); !errors.Is(err, vault.ErrInvalid) {
		t.Fatalf("draft survived changePassphrase: %v", err)
	}

	draft3, err := open.service.PrepareDraft(vault.Record{ID: "rec_phone", Fields: map[string]string{"phone": "13911114444"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.disablePassphrase(t.Context(), pass2); err != nil {
		t.Fatal(err)
	}
	if _, err := open.service.ValidateDraft(draft3.DraftID, draft3.ExpectedVersion+1); !errors.Is(err, vault.ErrInvalid) {
		t.Fatalf("draft survived disablePassphrase: %v", err)
	}
}

// TestVaultAppSessionStateMachineProperty runs a 20-seed deterministic state
// machine test comparing vaultApp's passphrase/session lifecycle against an
// explicit reference model, with anti-vacuity counters covering every transition.
func TestVaultAppSessionStateMachineProperty(t *testing.T) {
	type model struct {
		mode       store.KeyMode
		locked     bool
		autoLocked bool
		passphrase string
		lastActive time.Time
		hasDraft   bool
	}
	type counts struct {
		enables        int
		changes        int
		changeRejected int
		disables       int
		unlocks        int
		manualLocks    int
		autoLocks      int
		touchOK        int
		touchExpired   int
		reloads        int
		draftsCleared  int
	}

	const seeds = 20
	for seed := uint64(1); seed <= seeds; seed++ {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed*6364136223846793005+17))
			now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
			app := newVaultApp()
			app.now = func() time.Time { return now }
			app.configure(t.Context(), t.TempDir(), testVaultKey, "en", nil)

			open, _ := app.snapshot()
			if _, err := open.service.Save(vault.ActorOwnerUI, 0, vault.Change{
				Subject: &vault.Subject{ID: "subj_self", Kind: vault.Person, Title: "Myself"},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := open.service.Save(vault.ActorOwnerUI, 1, vault.Change{
				Record: &vault.Record{
					ID: "rec_phone", TemplateID: "contact", SubjectID: "subj_self", Title: "Phone",
					Fields: map[string]string{"phone": "13812345678"},
				},
			}); err != nil {
				t.Fatal(err)
			}

			m := model{mode: store.KeyModeVaultKey}
			var c counts
			var lastDraft vault.Draft
			passSeq := 0
			nextPass := func() string {
				passSeq++
				return fmt.Sprintf("seed-%02d-pass-%02d", seed, passSeq)
			}

			expired := func() bool {
				return m.mode == store.KeyModePassphrase && !m.locked && !m.lastActive.IsZero() && now.Sub(m.lastActive) >= idleLockTimeout
			}

			assertMatches := func(step int) {
				t.Helper()
				if expired() {
					m.locked = true
					m.autoLocked = true
					m.lastActive = time.Time{}
					m.hasDraft = false
					c.autoLocks++
				}
				st, _ := app.snapshot()
				if m.mode == store.KeyModeVaultKey {
					if st.status != vaultReady || st.store == nil || st.store.KeyMode() != store.KeyModeVaultKey || st.store.IsLocked() {
						t.Fatalf("seed %d step %d: expected vault_key ready, got status=%v mode=%v locked=%v",
							seed, step, st.status, st.store.KeyMode(), st.store.IsLocked())
					}
					return
				}
				if m.locked {
					if st.status != vaultLockedPassphrase || st.store == nil || !st.store.IsLocked() || st.store.KeyMode() != store.KeyModePassphrase {
						t.Fatalf("seed %d step %d: expected locked passphrase, got status=%v locked=%v", seed, step, st.status, st.store.IsLocked())
					}
					if app.wasAutoLocked() != m.autoLocked {
						t.Fatalf("seed %d step %d: autoLocked=%v, want %v", seed, step, app.wasAutoLocked(), m.autoLocked)
					}
					return
				}
				if st.status != vaultReady || st.store == nil || st.store.IsLocked() || st.store.KeyMode() != store.KeyModePassphrase {
					t.Fatalf("seed %d step %d: expected unlocked passphrase, got status=%v locked=%v", seed, step, st.status, st.store.IsLocked())
				}
			}

			// Structured prefix guarantees every seed exercises all critical transitions,
			// followed by seeded randomized interleavings.
			for step := range 40 {
				var op int
				switch step {
				case 0:
					op = 0 // enablePassphrase (with pending draft cleared)
				case 1:
					op = 2 // touchActivity while valid
				case 2:
					op = 3 // advanceClock past timeout + touchActivity must auto-lock
				case 3:
					op = 4 // unlock
				case 4:
					op = 5 // advanceClock past timeout + changePassphrase must fail & auto-lock
				case 5:
					op = 4 // unlock
				case 6:
					op = 1 // changePassphrase while valid
				case 7:
					op = 6 // lockNow
				case 8:
					op = 4 // unlock
				case 9:
					op = 7 // reload -> locked passphrase
				case 10:
					op = 4 // unlock
				case 11:
					op = 8 // disablePassphrase
				default:
					op = rng.IntN(9)
				}

				switch op {
				case 0: // enablePassphrase
					if m.mode == store.KeyModeVaultKey {
						cur, _ := app.snapshot()
						d, err := cur.service.PrepareDraft(vault.Record{ID: "rec_phone", Fields: map[string]string{"phone": "13800009999"}})
						if err != nil {
							t.Fatalf("seed %d step %d prepareDraft: %v", seed, step, err)
						}
						lastDraft = d
						m.hasDraft = true
						p := nextPass()
						if err := app.enablePassphrase(p); err != nil {
							t.Fatalf("seed %d step %d enablePassphrase: %v", seed, step, err)
						}
						if _, err := cur.service.ValidateDraft(lastDraft.DraftID, lastDraft.ExpectedVersion+1); !errors.Is(err, vault.ErrInvalid) {
							t.Fatalf("seed %d step %d: draft not cleared on enablePassphrase: %v", seed, step, err)
						}
						m.mode = store.KeyModePassphrase
						m.locked = false
						m.autoLocked = false
						m.passphrase = p
						m.lastActive = now
						m.hasDraft = false
						c.enables++
						c.draftsCleared++
					} else {
						if err := app.enablePassphrase(nextPass()); !errors.Is(err, store.ErrKeyMode) {
							t.Fatalf("seed %d step %d redundant enablePassphrase = %v, want ErrKeyMode", seed, step, err)
						}
					}

				case 1: // changePassphrase (valid or expired/locked)
					p := nextPass()
					err := app.changePassphrase(m.passphrase, p)
					if m.mode != store.KeyModePassphrase || m.locked {
						if !errors.Is(err, store.ErrLocked) {
							t.Fatalf("seed %d step %d changePassphrase while locked/vault_key = %v, want ErrLocked", seed, step, err)
						}
						c.changeRejected++
					} else if expired() {
						if !errors.Is(err, store.ErrLocked) {
							t.Fatalf("seed %d step %d changePassphrase while expired = %v, want ErrLocked", seed, step, err)
						}
						m.locked = true
						m.autoLocked = true
						m.lastActive = time.Time{}
						c.autoLocks++
						c.changeRejected++
					} else {
						if err != nil {
							t.Fatalf("seed %d step %d changePassphrase failed: %v", seed, step, err)
						}
						m.passphrase = p
						m.lastActive = now
						m.autoLocked = false
						c.changes++
					}

				case 2: // touchActivity on current snapshot
					cur, _ := app.snapshot()
					if expired() {
						m.locked = true
						m.autoLocked = true
						m.lastActive = time.Time{}
						c.autoLocks++
					}
					if m.mode == store.KeyModePassphrase && !m.locked {
						now = now.Add(5 * time.Minute)
						if !app.touchActivity(cur) {
							t.Fatalf("seed %d step %d touchActivity failed before expiry", seed, step)
						}
						m.lastActive = now
						c.touchOK++
					}

				case 3: // advance past idle timeout and verify touchActivity auto-locks
					cur, _ := app.snapshot()
					if m.mode == store.KeyModePassphrase && !m.locked {
						now = now.Add(idleLockTimeout + time.Second)
						if app.touchActivity(cur) {
							t.Fatalf("seed %d step %d touchActivity revived expired session", seed, step)
						}
						m.locked = true
						m.autoLocked = true
						m.lastActive = time.Time{}
						c.autoLocks++
						c.touchExpired++
					} else {
						now = now.Add(time.Minute)
					}

				case 4: // unlock
					if m.mode == store.KeyModePassphrase && m.locked {
						if _, err := app.unlock(m.passphrase); err != nil {
							t.Fatalf("seed %d step %d unlock failed: %v", seed, step, err)
						}
						m.locked = false
						m.autoLocked = false
						m.lastActive = now
						c.unlocks++
					} else {
						if _, err := app.unlock("any-passphrase"); !errors.Is(err, store.ErrKeyMode) {
							t.Fatalf("seed %d step %d unlock while not locked = %v, want ErrKeyMode", seed, step, err)
						}
					}

				case 5: // advance past timeout and try changePassphrase without prior snapshot
					if m.mode == store.KeyModePassphrase && !m.locked {
						now = now.Add(idleLockTimeout + 2*time.Second)
						if err := app.changePassphrase(m.passphrase, nextPass()); !errors.Is(err, store.ErrLocked) {
							t.Fatalf("seed %d step %d expired changePassphrase = %v, want ErrLocked", seed, step, err)
						}
						m.locked = true
						m.autoLocked = true
						m.lastActive = time.Time{}
						c.autoLocks++
						c.changeRejected++
					}

				case 6: // lockNow
					locked := app.lockNow()
					if m.mode == store.KeyModePassphrase && !m.locked {
						if !locked {
							t.Fatalf("seed %d step %d lockNow returned false while unlocked", seed, step)
						}
						m.locked = true
						m.autoLocked = false
						m.lastActive = time.Time{}
						c.manualLocks++
					} else if locked {
						t.Fatalf("seed %d step %d lockNow returned true while already locked or in vault_key mode", seed, step)
					}

				case 7: // reload
					app.reload(t.Context())
					if m.mode == store.KeyModePassphrase {
						m.locked = true
						m.autoLocked = false
						m.lastActive = time.Time{}
					}
					c.reloads++

				case 8: // disablePassphrase
					err := app.disablePassphrase(t.Context(), m.passphrase)
					if m.mode != store.KeyModePassphrase || m.locked {
						if !errors.Is(err, store.ErrLocked) {
							t.Fatalf("seed %d step %d disablePassphrase while locked/vault_key = %v, want ErrLocked", seed, step, err)
						}
					} else if expired() {
						if !errors.Is(err, store.ErrLocked) {
							t.Fatalf("seed %d step %d disablePassphrase while expired = %v, want ErrLocked", seed, step, err)
						}
						m.locked = true
						m.autoLocked = true
						m.lastActive = time.Time{}
						c.autoLocks++
					} else {
						if err != nil {
							t.Fatalf("seed %d step %d disablePassphrase failed: %v", seed, step, err)
						}
						m.mode = store.KeyModeVaultKey
						m.locked = false
						m.autoLocked = false
						m.lastActive = time.Time{}
						c.disables++
					}
				}
				assertMatches(step)
			}

			// Anti-vacuity gates: every seed must exercise all core session transitions.
			if c.enables < 1 || c.changes < 1 || c.changeRejected < 1 || c.disables < 1 ||
				c.unlocks < 4 || c.manualLocks < 1 || c.autoLocks < 2 || c.touchOK < 1 ||
				c.touchExpired < 1 || c.reloads < 1 || c.draftsCleared < 1 {
				t.Fatalf("seed %d insufficient state-machine coverage: %+v", seed, c)
			}
		})
	}
}

type hookSnapshotStore struct {
	base   vault.SnapshotStore
	onLoad func()
}

func (h *hookSnapshotStore) Load() ([]byte, uint64, bool, error) {
	if h.onLoad != nil {
		h.onLoad()
	}
	return h.base.Load()
}

func (h *hookSnapshotStore) Save(expectedVersion uint64, payload []byte) (uint64, error) {
	return h.base.Save(expectedVersion, payload)
}

func TestPlaintextRevealRollsBackRequestIDWhenFinalSessionCheckFails(t *testing.T) {
	t.Run("idle_timeout_between_snapshot_and_touch_does_not_burn_request_id", func(t *testing.T) {
		base := time.Date(2027, 4, 1, 10, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		now := base
		advanceOnSecondCall := false
		calls := 0
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			if advanceOnSecondCall {
				calls++
				if calls >= 2 {
					now = base.Add(20 * time.Minute)
				}
			}
			return now
		}

		host := &blockingKeyHost{}
		app := host.start(t, t.TempDir(), clock)
		open, _ := app.snapshot()
		if _, err := open.service.Save(vault.ActorOwnerUI, 1, vault.Change{Record: &vault.Record{
			ID: "rec_phone", SubjectID: "self", TemplateID: "contact",
			Fields: map[string]string{"phone": "13812345678"},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := app.enablePassphrase("roll-back-pass-1"); err != nil {
			t.Fatalf("enablePassphrase: %v", err)
		}
		if !app.lockNow() {
			t.Fatal("lockNow failed")
		}
		if _, err := app.unlock("roll-back-pass-1"); err != nil {
			t.Fatalf("unlock: %v", err)
		}
		unlocked, _ := app.snapshot()
		origSvc := unlocked.service

		// First clock read (toolSnapshot) is within idle timeout; second read
		// (touchActivity after BeginOneTimeReveal) exceeds the timeout and auto-locks.
		clockMu.Lock()
		advanceOnSecondCall = true
		calls = 0
		clockMu.Unlock()

		raw, err := json.Marshal(wire.MCPToolDoParams{
			Contribution: plaintextTool,
			RequestID:    "req_idle_rollback",
			Args:         wire.MCPToolArguments(`{"record_id":"rec_phone","fields":["phone"]}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := app.commitDraft(t.Context(), raw)
		if res != nil {
			t.Fatalf("commitDraft returned plaintext after idle timeout: %+v", res)
		}
		var rpc *ext.Error
		if !errors.As(err, &rpc) || rpc.Code != "locked" {
			t.Fatalf("commitDraft err = %v, want locked", err)
		}
		if !app.wasAutoLocked() {
			t.Fatal("expected vault to auto-lock on expired touchActivity")
		}
		// Verify origSvc did not mark req_idle_rollback as replayed; because the
		// store is now locked, BeginOneTimeReveal must report store.ErrLocked,
		// not vault.ErrReplay.
		if _, err := origSvc.BeginOneTimeReveal(vault.Selection{RecordID: "rec_phone", Fields: []string{"phone"}}, "req_idle_rollback"); !errors.Is(err, store.ErrLocked) {
			t.Fatalf("origSvc.BeginOneTimeReveal after rolled-back auto-lock = %v, want store.ErrLocked (not ErrReplay)", err)
		}
	})

	t.Run("final_touch_failure_rolls_back_same_service_request_id", func(t *testing.T) {
		host := &blockingKeyHost{}
		app := host.start(t, t.TempDir(), nil)
		open, _ := app.snapshot()
		if _, err := open.service.Save(vault.ActorOwnerUI, 1, vault.Change{Record: &vault.Record{
			ID: "rec_phone", SubjectID: "self", TemplateID: "contact",
			Fields: map[string]string{"phone": "13812345678"},
		}}); err != nil {
			t.Fatal(err)
		}

		// Wrap the store so that on the first projection load (after toolSnapshot
		// succeeded), app.state transitions away from vaultReady, causing the final
		// touchActivity(open) check to fail deterministically.
		failOnce := true
		hooked := &hookSnapshotStore{
			base: open.store,
			onLoad: func() {
				app.mu.Lock()
				if failOnce {
					failOnce = false
					app.state.status = vaultLockedPassphrase
				}
				app.mu.Unlock()
			},
		}
		svc := vault.NewService(hooked)
		app.mu.Lock()
		app.state.service = svc
		app.mu.Unlock()

		raw, err := json.Marshal(wire.MCPToolDoParams{
			Contribution: plaintextTool,
			RequestID:    "req_same_svc_retry",
			Args:         wire.MCPToolArguments(`{"record_id":"rec_phone","fields":["phone"]}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := app.commitDraft(t.Context(), raw)
		if res != nil {
			t.Fatalf("commitDraft returned plaintext when touchActivity failed: %+v", res)
		}
		var rpc *ext.Error
		if !errors.As(err, &rpc) || rpc.Code != "locked" {
			t.Fatalf("commitDraft err = %v, want locked", err)
		}

		// Restore vaultReady on the exact same service instance and retry the
		// approved request_id: it must succeed once, then fail with replay.
		app.mu.Lock()
		app.state.status = vaultReady
		app.mu.Unlock()

		res, err = app.commitDraft(t.Context(), raw)
		if err != nil {
			t.Fatalf("retry of rolled-back request_id failed: %v", err)
		}
		got, ok := res.(wire.MCPToolCallResult)
		if !ok || got.Text != "13812345678" {
			t.Fatalf("retry result = %#v, want plaintext 13812345678", res)
		}
		if res2, err := app.commitDraft(t.Context(), raw); res2 != nil || !errors.As(err, &rpc) || rpc.Code != "replay" {
			t.Fatalf("replay after successful commit = (%#v, %v), want replay", res2, err)
		}
	})
}
