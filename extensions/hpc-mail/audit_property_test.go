package main

import (
	"context"
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// --- lifecycle: settings.check closes its short-lived client idle conns ---

type auditCloseTransport struct {
	closes atomic.Int64
	reply  string
}

func (t *auditCloseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.reply == "" {
		t.reply = `{"data":{"key":{"id":1,"scopes":["mail.read"]},"user":{"id":1,"username":"u"}}}`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(t.reply)),
		Request:    r,
	}, nil
}

func (t *auditCloseTransport) CloseIdleConnections() { t.closes.Add(1) }

func TestAuditSettingsCheckClientIdleConnectionsClosed(t *testing.T) {
	rt := &auditCloseTransport{}
	original := newSettingsCheckClient
	newSettingsCheckClient = func(wire.SettingsCheckParams) *http.Client {
		return &http.Client{Transport: rt}
	}
	t.Cleanup(func() { newSettingsCheckClient = original })

	a := newApp(true, nil)
	params := wire.SettingsCheckParams{
		Config:  json.RawMessage(`{"base_url":"https://mail.example"}`),
		Secrets: map[string]string{"api_key": "hpcm_settings_close_0001"},
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	resAny, err := a.settingsNamespace(context.Background(), "check", raw)
	if err != nil {
		t.Fatalf("settings.check error: %v", err)
	}
	res, ok := resAny.(wire.SettingsCheckResult)
	if !ok || !res.Ok {
		t.Fatalf("expected successful check, got %#v", resAny)
	}
	if got := rt.closes.Load(); got != 1 {
		t.Fatalf("expected exactly one CloseIdleConnections on the temporary client, got %d", got)
	}
}

// --- lifecycle: re-init closes the previous client idle pool outside lock ---

func TestAuditInitClosesPreviousClientIdleConnections(t *testing.T) {
	rt := &auditCloseTransport{}
	a := newApp(true, &http.Client{Transport: rt})
	in := func(key string) *ext.Init {
		return auditInitParams(t, t.TempDir(), `{"base_url":"https://mail.example"}`, key)
	}
	if _, err := a.init(nil, in("hpcm_rotate_alpha_0001"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.init(nil, in("hpcm_rotate_bravo_0002"), nil); err != nil {
		t.Fatal(err)
	}
	if got := rt.closes.Load(); got < 1 {
		t.Fatalf("expected previous client idle connections closed on re-init, got %d", got)
	}
}

// --- storage: bounded read/write size guard ---

func TestAuditStateFileSizeBound(t *testing.T) {
	original := maxStateFileBytes
	maxStateFileBytes = 64
	t.Cleanup(func() { maxStateFileBytes = original })

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state.json"), make([]byte, 256), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStateStore(dir); err == nil {
		t.Fatal("oversized state file must be rejected")
	}

	s := &stateStore{path: filepath.Join(dir, "state.json")}
	err := s.writeAtomicAndCommitLocked(persistedState{
		Version: 1,
		Scopes: map[string]*scopeState{
			"scope": {KnownAddresses: []string{strings.Repeat("a", 200)}},
		},
	}, func(fn func() error) error { return fn() }, nil)
	if err == nil {
		t.Fatal("oversized encoded state must fail before writing")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".state-") {
			t.Fatalf("temp file left behind: %s", entry.Name())
		}
	}
}

// --- strict JSON unit edges ---

func TestAuditStrictObjectEdges(t *testing.T) {
	valid := []byte(`{"a":[1,{"b":2}]}`)
	if err := checkStrictObject(valid, 1<<20); err != nil {
		t.Fatalf("valid object rejected: %v", err)
	}
	for name, raw := range map[string][]byte{
		"trailing":   []byte(`{"a":1} {"b":2}`),
		"array root": []byte(`[1,2]`),
		"dup fold":   []byte(`{"a":1,"A":2}`),
		"depth":      []byte(`{"a":` + strings.Repeat(`{"b":`, 70) + `1` + strings.Repeat(`}`, 70) + `}`),
	} {
		if err := checkStrictObject(raw, 1<<20); err == nil {
			t.Fatalf("%s must be rejected", name)
		}
	}
	if err := checkKnownSpelling([]byte(`{"BASE_URL":"x"}`), map[string]struct{}{"base_url": {}}); err == nil {
		t.Fatal("case variant of known key must be rejected")
	}
	if err := checkKnownSpelling([]byte(`{"future_key":1}`), map[string]struct{}{"base_url": {}}); err != nil {
		t.Fatalf("additive unknown key must be allowed: %v", err)
	}
	var cfg config
	if err := decodeStrictObjectInto(nil, &cfg, maxConfigBytes); err != nil {
		t.Fatalf("empty config must decode: %v", err)
	}
	if err := decodeStrictObjectInto([]byte("null"), &cfg, maxConfigBytes); err != nil {
		t.Fatalf("null config must decode: %v", err)
	}
}

// --- bounded seeded property test for the epoch/metaSeq generation state machine ---

func TestAuditEpochGenerationPropertySeeded(t *testing.T) {
	const seeds = 12
	for seed := int64(1); seed <= seeds; seed++ {
		t.Run("seed", func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			a := newApp(true, nil)
			if _, err := a.init(nil, auditInitParams(t, t.TempDir(),
				`{"base_url":"https://mail.example","allowed_addresses":["alice@example.org"]}`,
				"hpcm_property_seed_0001"), nil); err != nil {
				t.Fatal(err)
			}
			norm, err := config{BaseURL: "https://mail.example", AllowedAddresses: []string{"alice@example.org"}}.normalize(true)
			if err != nil {
				t.Fatal(err)
			}
			me := &meData{
				Key:  apiKeyMeta{ID: 1, Scopes: []string{"mail.read", "mailbox.read"}},
				User: userMeta{ID: 1, Username: "alice"},
			}
			owned := []mailbox{{ID: 1, Address: "alice@example.org", Domain: "example.org"}}
			policyA := newIsolationPolicy(norm, me, true, owned, nil)
			fpA := accountScopeFingerprint(norm.BaseURL, me, "hpcm_property_seed_0001", policyA)
			fpB := accountScopeFingerprint(norm.BaseURL, me, "hpcm_property_seed_0002", policyA)

			var writerOps, successfulUpdates, staleRejected, authBumps, clears, readerSnapshots atomic.Int64
			var readersDone sync.WaitGroup
			stop := make(chan struct{})
			// Handshake channel: readers publish the epoch they observed; the
			// writer waits for each published generation, which guarantees real
			// concurrent reads with no timed waits.
			seen := make(chan uint64, 1024)
			waitSeen := func(want uint64) {
				for {
					got := <-seen
					if got == want {
						return
					}
				}
			}
			for r := 0; r < 4; r++ {
				readersDone.Add(1)
				go func() {
					defer readersDone.Done()
					for {
						select {
						case <-stop:
							return
						default:
						}
						snap := a.snapshot()
						if snap.client == nil || !snap.client.configured() {
							t.Errorf("reader observed unconfigured client")
							return
						}
						if snap.scopeFP != "" {
							if len(snap.scopeFP) != 32 {
								t.Errorf("reader observed malformed scopeFP %q", snap.scopeFP)
								return
							}
							for _, c := range snap.scopeFP {
								if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
									t.Errorf("reader observed non-hex scopeFP %q", snap.scopeFP)
									return
								}
							}
						}
						readerSnapshots.Add(1)
						select {
						case seen <- snap.authEpoch:
						default:
						}
					}
				}()
			}

			currentEpoch := uint64(2)
			appliedSeq := uint64(0)
			activeFP := fpA

			// Guarantee at least one applied sequence before any stale replay.
			e0, s0 := a.beginMetaRefresh()
			if newEpoch, ok := a.updateAccountState(e0, s0, me, true, owned, nil, policyA, fpA); !ok || newEpoch != currentEpoch {
				t.Fatalf("initial update failed: ok=%v epoch=%d", ok, newEpoch)
			}
			successfulUpdates.Add(1)
			appliedSeq = s0
			waitSeen(currentEpoch)

			const ops = 40
			for i := 0; i < ops; i++ {
				e, s := a.beginMetaRefresh()
				if e != currentEpoch {
					t.Fatalf("epoch drift before op %d: got %d want %d", i, e, currentEpoch)
				}
				switch rng.Intn(5) {
				case 0, 1, 2:
					newEpoch, ok := a.updateAccountState(e, s, me, true, owned, nil, policyA, activeFP)
					writerOps.Add(1)
					if !ok || newEpoch != currentEpoch {
						t.Fatalf("same-scope update rejected at op %d: ok=%v epoch=%d", i, ok, newEpoch)
					}
					successfulUpdates.Add(1)
					appliedSeq = s
				case 3:
					stale := appliedSeq - 1
					_, ok := a.updateAccountState(e, stale, me, true, owned, nil, policyA, activeFP)
					writerOps.Add(1)
					if ok {
						t.Fatalf("stale metaSeq accepted at op %d", i)
					}
					staleRejected.Add(1)
				default:
					alt := fpB
					if activeFP == fpB {
						alt = fpA
					}
					newEpoch, ok := a.updateAccountState(e, s, me, true, owned, nil, policyA, alt)
					writerOps.Add(1)
					if !ok || newEpoch != currentEpoch+1 {
						t.Fatalf("auth-change update failed at op %d: ok=%v newEpoch=%d want %d", i, ok, newEpoch, currentEpoch+1)
					}
					authBumps.Add(1)
					currentEpoch = newEpoch
					activeFP = alt
					appliedSeq = s
				}
				waitSeen(currentEpoch)
			}

			oldEpoch := currentEpoch
			e, s := a.beginMetaRefresh()
			if e != currentEpoch {
				t.Fatalf("expected current epoch %d got %d", currentEpoch, e)
			}
			if _, err := a.requireEpochSnapshot(oldEpoch + 1); err == nil {
				t.Fatal("future epoch guard unexpectedly succeeded")
			}
			if ok := a.clearAccountAuthIfCurrent(e, s, errAuthEpochChanged); !ok {
				t.Fatal("clearAccountAuthIfCurrent rejected the current epoch")
			}
			clears.Add(1)
			waitSeen(oldEpoch + 1)
			if _, err := a.requireEpochSnapshot(oldEpoch); err == nil {
				t.Fatal("snapshot after revoke must be rejected")
			}

			close(stop)
			readersDone.Wait()

			if writerOps.Load() != ops {
				t.Fatalf("only %d/%d writer operations ran", writerOps.Load(), ops)
			}
			if successfulUpdates.Load() < 1 {
				t.Fatal("no successful updates exercised")
			}
			if staleRejected.Load() < 1 {
				t.Fatal("no stale-sequence rejection exercised")
			}
			if authBumps.Load() < 2 {
				t.Fatalf("expected at least 2 auth-generation bumps, got %d", authBumps.Load())
			}
			if clears.Load() != 1 {
				t.Fatal("revocation clear did not run")
			}
			if rs := readerSnapshots.Load(); rs < ops {
				t.Fatalf("only %d concurrent reader snapshots; property was vacuous", rs)
			}
		})
	}
}
