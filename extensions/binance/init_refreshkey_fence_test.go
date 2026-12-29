package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func genTestEd25519PEM(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func makeBinanceInit(dir, cfgJSON, apiKey, privPEM string) *ext.Init {
	secrets := map[string]string{}
	if apiKey != "" {
		secrets["api_key"] = apiKey
	}
	if privPEM != "" {
		secrets["ed25519_private_key"] = privPEM
	}
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(cfgJSON),
		Secrets:   secrets,
		Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: dir},
	}}
}

// TestInitResetsPermsAndStatusAcrossKeyRotation verifies that rotating or clearing
// API credentials in app.init resets stale keyPerms, lastOK, and lastErr so a newly
// installed key never inherits the old key's Checked status or stale errors.
func TestInitResetsPermsAndStatusAcrossKeyRotation(t *testing.T) {
	a := newApp()
	a.noLoop = true
	dir := t.TempDir()
	keyA := "SYNTH_BINANCE_KEY_AAAAAAAAAAAAAAAAAAAA"
	keyB := "SYNTH_BINANCE_KEY_BBBBBBBBBBBBBBBBBBBB"
	pemA := genTestEd25519PEM(t)
	pemB := genTestEd25519PEM(t)

	if _, err := a.init(t.Context(), makeBinanceInit(dir, `{}`, keyA, pemA), nil); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.perms = keyPerms{Checked: true, Spot: true, Futures: true}
	a.locked = ""
	a.lastOK = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	a.lastErr = errors.New("old key error")
	a.mu.Unlock()

	// Rotate to key B: perms.Checked must reset to false, lastOK/lastErr must clear,
	// and status() must not falsely report no_permission before key B is checked.
	if _, err := a.init(t.Context(), makeBinanceInit(dir, `{}`, keyB, pemB), nil); err != nil {
		t.Fatal(err)
	}
	a.mu.RLock()
	perms := a.perms
	lastOK := a.lastOK
	lastErr := a.lastErr
	a.mu.RUnlock()
	if perms.Checked || perms.Spot || perms.Futures {
		t.Fatalf("stale keyPerms survived key rotation: %+v", perms)
	}
	if !lastOK.IsZero() || lastErr != nil {
		t.Fatalf("stale status timestamps/errors survived rotation: lastOK=%v lastErr=%v", lastOK, lastErr)
	}
	st := a.status()
	if st["state"] == "no_permission" || st["state"] == "error" {
		t.Fatalf("freshly rotated key reported stale state: %+v", st)
	}
}

// TestRefreshKeyFencedAgainstClientRotationAndCancel verifies that an in-flight
// refreshKey belonging to a replaced client cannot unlock/lock the new client or
// raise a stale key_problem alert, and that context cancellation does not overwrite a.locked.
func TestRefreshKeyFencedAgainstClientRotationAndCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var keyHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/time":
			_, _ = w.Write([]byte(`{"serverTime":1798449000000}`))
		case "/sapi/v1/account/apiRestrictions":
			if keyHits.Add(1) == 1 {
				close(started)
				<-release
			}
			// Valid read/spot key with no forbidden perms.
			_, _ = w.Write([]byte(`{"enableReading":true,"enableSpotAndMarginTrading":true,"enableWithdrawals":false,"enableInternalTransfer":false,"enableFutures":false,"enableMargin":false,"enableVanillaOptions":false,"permitsUniversalTransfer":false,"ipRestrict":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := newApp()
	a.noLoop = true
	a.hostURL = func(string) string { return srv.URL }
	dir := t.TempDir()
	keyA := "SYNTH_BINANCE_KEY_AAAAAAAAAAAAAAAAAAAA"
	keyB := "SYNTH_BINANCE_KEY_BBBBBBBBBBBBBBBBBBBB"
	pemA := genTestEd25519PEM(t)
	pemB := genTestEd25519PEM(t)

	if _, err := a.init(t.Context(), makeBinanceInit(dir, `{}`, keyA, pemA), nil); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.refreshKey(context.Background(), time.Now())
	}()

	<-started
	// Rotate to key B while key A's refreshKey is blocked in flight.
	if _, err := a.init(t.Context(), makeBinanceInit(dir, `{}`, keyB, pemB), nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done

	a.mu.RLock()
	perms := a.perms
	locked := a.locked
	a.mu.RUnlock()
	if perms.Checked || locked == "" {
		t.Fatalf("stale refreshKey from key A unlocked key B: perms=%+v locked=%q", perms, locked)
	}

	// Canceled refreshKey for the current client must not overwrite locked with "context canceled".
	a.mu.Lock()
	a.perms = keyPerms{Checked: true, Spot: true}
	a.locked = ""
	a.mu.Unlock()

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	a.refreshKey(cancelCtx, time.Now())

	a.mu.RLock()
	lockedAfterCancel := a.locked
	a.mu.RUnlock()
	if lockedAfterCancel != "" {
		t.Fatalf("canceled refreshKey overwrote unlocked state with %q", lockedAfterCancel)
	}
}

// TestRoundRecordsAreFencedAcrossClientRotation verifies that an in-flight
// background round using a replaced client cannot poison the new client's status.
func TestRoundRecordsAreFencedAcrossClientRotation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
			<-release
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":-1000,"msg":"stale backend failure"}`))
	}))
	defer srv.Close()

	a := newApp()
	a.noLoop = true
	a.hostURL = func(string) string { return srv.URL }
	dir := t.TempDir()
	keyA := "SYNTH_BINANCE_KEY_AAAAAAAAAAAAAAAAAAAA"
	keyB := "SYNTH_BINANCE_KEY_BBBBBBBBBBBBBBBBBBBB"
	pemA := genTestEd25519PEM(t)
	pemB := genTestEd25519PEM(t)

	if _, err := a.init(t.Context(), makeBinanceInit(dir, `{}`, keyA, pemA), nil); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.round(context.Background(), time.Now(), func(name string, _ time.Duration, _ time.Time) bool {
			return name == "prices"
		})
	}()

	<-started
	if _, err := a.init(t.Context(), makeBinanceInit(dir, `{}`, keyB, pemB), nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done

	a.mu.RLock()
	gotErr := a.lastErr
	gotOK := a.lastOK
	a.mu.RUnlock()
	if gotErr != nil || !gotOK.IsZero() {
		t.Fatalf("stale round poisoned new generation status: lastErr=%v lastOK=%v", gotErr, gotOK)
	}
}

// TestBinanceGenerationFencingRapidProperties checks bounded state-machine invariants
// across interleaved init rotations, stale/current refreshKey completions, and recordFor writes.
func TestBinanceGenerationFencingRapidProperties(t *testing.T) {
	pemPool := []string{genTestEd25519PEM(t), genTestEd25519PEM(t)}
	dir := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		var mu sync.Mutex
		allowWithdrawals := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v3/time":
				_, _ = w.Write([]byte(`{"serverTime":1798449000000}`))
			case "/sapi/v1/account/apiRestrictions":
				mu.Lock()
				wd := allowWithdrawals
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"enableReading":              true,
					"enableSpotAndMarginTrading": true,
					"enableWithdrawals":          wd,
					"ipRestrict":                 true,
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		a := newApp()
		a.noLoop = true
		a.hostURL = func(string) string { return srv.URL }

		steps := rapid.IntRange(4, 16).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // rotate key
				idx := rapid.IntRange(0, 1).Draw(rt, "keyIdx")
				key := "SYNTH_BINANCE_KEY_AAAAAAAAAAAAAAAAAAAA"
				if idx == 1 {
					key = "SYNTH_BINANCE_KEY_BBBBBBBBBBBBBBBBBBBB"
				}
				if _, err := a.init(context.Background(), makeBinanceInit(dir, `{}`, key, pemPool[idx]), nil); err != nil {
					rt.Fatal(err)
				}
				a.mu.RLock()
				if a.perms.Checked || a.lastErr != nil || !a.lastOK.IsZero() {
					a.mu.RUnlock()
					rt.Fatalf("init failed to reset perms/lastErr/lastOK")
				}
				a.mu.RUnlock()
			case 1: // clear credentials
				if _, err := a.init(context.Background(), makeBinanceInit(dir, `{}`, "", ""), nil); err != nil {
					rt.Fatal(err)
				}
				a.mu.RLock()
				if a.perms.Checked || a.locked == "" || a.lastErr != nil || !a.lastOK.IsZero() {
					a.mu.RUnlock()
					rt.Fatalf("credential clear left stale state")
				}
				a.mu.RUnlock()
			case 2: // refreshKey with current client (valid or rejected)
				if a.client().signer == nil {
					continue
				}
				mu.Lock()
				allowWithdrawals = rapid.Bool().Draw(rt, "wd")
				wd := allowWithdrawals
				mu.Unlock()
				a.refreshKey(context.Background(), time.Now())
				a.mu.RLock()
				checked, locked := a.perms.Checked, a.locked
				a.mu.RUnlock()
				if !checked {
					rt.Fatalf("current refreshKey did not mark Checked")
				}
				if wd && locked == "" {
					rt.Fatalf("withdrawals-enabled key was not locked")
				}
				if !wd && locked != "" {
					rt.Fatalf("clean key stayed locked: %q", locked)
				}
			case 3: // canceled refreshKey preserves locked/perms
				a.mu.RLock()
				beforePerms, beforeLocked := a.perms, a.locked
				a.mu.RUnlock()
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				a.refreshKey(cctx, time.Now())
				a.mu.RLock()
				if a.perms != beforePerms || a.locked != beforeLocked {
					a.mu.RUnlock()
					rt.Fatalf("canceled refreshKey mutated perms/locked")
				}
				a.mu.RUnlock()
			}
		}
	})
}
