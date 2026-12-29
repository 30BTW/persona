package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestLookupMasksIssuingAuthorityAndExpiryDocType(test *testing.T) {
	dir := test.TempDir()
	owner, version := seedLookup(test, dir, testVaultKey)
	version, err := owner.Save(vault.ActorOwnerUI, version, vault.Change{Record: &vault.Record{
		ID: "doc_iso", SubjectID: "self", TemplateID: "document", Title: "Passport",
		Fields: map[string]string{
			"doc_type": "张某某的护照", "holder_name": "张某某", "issuing_authority": "出入境管理局",
			"doc_number": "E12345678", "expiry_date": time.Now().AddDate(0, 0, 10).Format(time.DateOnly),
		},
	}})
	if err != nil {
		test.Fatal(err)
	}
	host := lookupHost(test, dir, testVaultKey)
	summary := lookupCall(test, host, `{"record_id":"doc_iso","fields":["issuing_authority"]}`, "")
	if !strings.Contains(summary, "L2") || strings.Contains(summary, "出入境管理局") {
		test.Fatalf("L2 issuing authority lookup leaked plaintext: %q", summary)
	}
	alerts := lookupCall(test, host, `{"expiring_within_days":30}`, "")
	if !strings.Contains(alerts, `"record_id":"doc_iso"`) || strings.Contains(alerts, "张某某") || strings.Contains(alerts, "E12345678") {
		test.Fatalf("expiry lookup leaked doc_type or protected fields: %q", alerts)
	}
	version, err = owner.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{
		RecordID: "doc_iso", FieldKey: "issuing_authority", Level: vault.L1, ConfirmedChatDisclosure: true,
	})
	if err != nil {
		test.Fatal(err)
	}
	if got := lookupCall(test, host, `{"record_id":"doc_iso","fields":["issuing_authority"]}`, ""); got != "出入境管理局" {
		test.Fatalf("confirmed L1 issuing authority lookup: %q", got)
	}
}

func TestPlaintextMCPToolBlocksReplayEndToEnd(t *testing.T) {
	dir := t.TempDir()
	owner, version := seedCard(t, dir)
	host := lookupHost(t, dir, testVaultKey)

	const args = `{"record_id":"contact","fields":["phone"]}`
	got := draftRPC(t, host, "do", plaintextTool, args, "mt_once_1", "")
	if got != "13812345678" {
		t.Fatalf("first plaintext reveal = %q, want 13812345678", got)
	}
	if _, _, err := owner.EditRecord(vault.ActorOwnerUI, version, vault.RecordEdit{
		ID:     "contact",
		Fields: map[string]string{"phone": "13987654321"},
	}); err != nil {
		t.Fatal(err)
	}
	draftRPC(t, host, "do", plaintextTool, args, "mt_once_1", "replay")

	const workers = 8
	start := make(chan struct{})
	codes := make(chan string, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var res struct{ Text string }
			err := host.Call("mcp_tools.do", map[string]any{
				"contribution": plaintextTool,
				"request_id":   "mt_once_concurrent",
				"args":         json.RawMessage(args),
			}, &res)
			if err == nil {
				if res.Text != "13987654321" {
					codes <- "bad_text:" + res.Text
					return
				}
				codes <- "ok"
				return
			}
			var rpc *ext.Error
			if errors.As(err, &rpc) {
				codes <- rpc.Code
				return
			}
			codes <- "unexpected:" + err.Error()
		}()
	}
	close(start)
	wg.Wait()
	close(codes)

	okCount, replayCount := 0, 0
	for c := range codes {
		switch c {
		case "ok":
			okCount++
		case "replay":
			replayCount++
		default:
			t.Fatalf("unexpected concurrent plaintext RPC outcome: %s", c)
		}
	}
	if okCount != 1 || replayCount != workers-1 {
		t.Fatalf("concurrent plaintext MCP ok=%d replay=%d, want 1/%d", okCount, replayCount, workers-1)
	}
}

func TestPlaintextReplayBlockedAcrossLockUnlockAutoLockAndReload(t *testing.T) {
	const pass = "replay-across-lock-pass"
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	_, version := seedCard(t, dir)

	app := newVaultApp()
	app.now = func() time.Time { return now }
	app.configure(t.Context(), dir, testVaultKey, "en", nil)

	doPlaintext := func(reqID string) (string, string) {
		raw := fmt.Sprintf(`{"contribution":%q,"request_id":%q,"args":{"record_id":"contact","fields":["phone"]}}`, plaintextTool, reqID)
		res, err := app.commitDraft(t.Context(), json.RawMessage(raw))
		if err != nil {
			var rpc *ext.Error
			if errors.As(err, &rpc) {
				return "", rpc.Code
			}
			return "", "err:" + err.Error()
		}
		return res.(wire.MCPToolCallResult).Text, ""
	}

	if err := app.enablePassphrase(pass); err != nil {
		t.Fatal(err)
	}
	version++

	// 1. Consume mt_lock_replay, manually lock + unlock, edit record, then replay -> must fail with replay.
	if text, code := doPlaintext("mt_lock_replay"); code != "" || text != "13812345678" {
		t.Fatalf("initial plaintext reveal = (%q, %q), want 13812345678", text, code)
	}
	if !app.lockNow() {
		t.Fatal("lockNow failed")
	}
	if _, err := app.unlock(pass); err != nil {
		t.Fatalf("unlock after lockNow: %v", err)
	}
	open, _ := app.snapshot()
	var err error
	if _, version, err = open.service.EditRecord(vault.ActorOwnerUI, version, vault.RecordEdit{
		ID:     "contact",
		Fields: map[string]string{"phone": "13987654321"},
	}); err != nil {
		t.Fatal(err)
	}
	if text, code := doPlaintext("mt_lock_replay"); code != "replay" || text != "" {
		t.Fatalf("replay after manual lock/unlock = (%q, %q), want replay", text, code)
	}

	// 2. Consume mt_autolock_replay, idle auto-lock + unlock, then replay -> must fail with replay.
	if text, code := doPlaintext("mt_autolock_replay"); code != "" || text != "13987654321" {
		t.Fatalf("pre-autolock reveal = (%q, %q), want 13987654321", text, code)
	}
	now = now.Add(idleLockTimeout + time.Minute)
	if text, code := doPlaintext("mt_while_expired"); code != "locked" || text != "" {
		t.Fatalf("reveal while expired = (%q, %q), want locked", text, code)
	}
	if _, err := app.unlock(pass); err != nil {
		t.Fatalf("unlock after auto-lock: %v", err)
	}
	if text, code := doPlaintext("mt_autolock_replay"); code != "replay" || text != "" {
		t.Fatalf("replay after idle auto-lock/unlock = (%q, %q), want replay", text, code)
	}
	// Rejected call while expired must NOT have burned mt_while_expired.
	if text, code := doPlaintext("mt_while_expired"); code != "" || text != "13987654321" {
		t.Fatalf("mt_while_expired after unlock = (%q, %q), want plaintext", text, code)
	}

	// 3. Consume mt_reload_replay, reload + unlock, then replay -> must fail with replay.
	if text, code := doPlaintext("mt_reload_replay"); code != "" || text != "13987654321" {
		t.Fatalf("pre-reload reveal = (%q, %q)", text, code)
	}
	app.reload(t.Context())
	if _, err := app.unlock(pass); err != nil {
		t.Fatalf("unlock after reload: %v", err)
	}
	if text, code := doPlaintext("mt_reload_replay"); code != "replay" || text != "" {
		t.Fatalf("replay after passphrase reload/unlock = (%q, %q), want replay", text, code)
	}

	// 4. Disable passphrase (vault-key mode), consume mt_vk_reload_replay, reload -> must still block replay.
	if err := app.disablePassphrase(t.Context(), pass); err != nil {
		t.Fatalf("disablePassphrase: %v", err)
	}
	if text, code := doPlaintext("mt_vk_reload_replay"); code != "" || text != "13987654321" {
		t.Fatalf("vault-key reveal = (%q, %q)", text, code)
	}
	app.reload(t.Context())
	if text, code := doPlaintext("mt_vk_reload_replay"); code != "replay" || text != "" {
		t.Fatalf("replay after vault-key reload = (%q, %q), want replay", text, code)
	}

	// 5. Reconfiguring to a distinct vault (different VaultID) isolates its ledger.
	otherDir := t.TempDir()
	seedCard(t, otherDir)
	app.configure(t.Context(), otherDir, testVaultKey, "en", nil)
	if text, code := doPlaintext("mt_lock_replay"); code != "" || text != "13812345678" {
		t.Fatalf("distinct vault should not inherit prior vault's replay ID: (%q, %q)", text, code)
	}
}

func TestVaultAppRevealReplayAcrossLifecycleProperty(t *testing.T) {
	// Multi-seed deterministic lifecycle property test over real Argon2id
	// passphrase transitions, lock/unlock, idle auto-lock, and reload cycles,
	// with anti-vacuity coverage counters across every transition class.
	type coverage struct {
		reveals      int
		replays      int
		lockUnlocks  int
		autoLocks    int
		reloads      int
		rotations    int
		l3Rejects    int
		lockedReject int
	}
	var cov coverage

	const seeds = 10
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*6364136223846793005+31))
		const pass1 = "rapid-lifecycle-pass-1"
		const pass2 = "rapid-lifecycle-pass-2"
		dir := t.TempDir()
		_, version := seedCard(t, dir)

		now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
		app := newVaultApp()
		app.now = func() time.Time { return now }
		app.configure(t.Context(), dir, testVaultKey, "en", nil)

		mode := store.KeyModeVaultKey
		locked := false
		pass := ""
		lastActive := time.Time{}
		phoneL3 := false
		consumed := map[string]bool{}
		var knownIDs []string
		seq := 0

		isExpired := func() bool {
			return mode == store.KeyModePassphrase && !locked && !lastActive.IsZero() && now.Sub(lastActive) >= idleLockTimeout
		}

		// Structured prefix guarantees each seed covers enable -> reveal -> lock -> unlock -> replay -> auto-lock -> unlock -> reload,
		// followed by seeded randomized interleavings.
		for step := range 22 {
			var op int
			switch step {
			case 0:
				op = 5 // enablePassphrase
			case 1:
				op = 0 // reveal
			case 2:
				op = 1 // lockNow
			case 3:
				op = 2 // unlock
			case 4:
				op = 0 // replay or reveal
			case 5:
				op = 3 // advance past idle timeout
			case 6:
				op = 0 // rejected while expired (auto-lock)
			case 7:
				op = 2 // unlock
			case 8:
				op = 4 // reload
			case 9:
				op = 2 // unlock
			case 10:
				op = 7 // toggle L3
			case 11:
				op = 0 // L3 reject
			case 12:
				op = 7 // toggle L2
			default:
				op = rng.IntN(8)
			}

			switch op {
			case 0: // request plaintext (fresh or replayed request_id)
				var reqID string
				if len(knownIDs) > 0 && step != 11 && (step == 4 || rng.IntN(2) == 0) {
					reqID = knownIDs[rng.IntN(len(knownIDs))]
				} else {
					seq++
					reqID = fmt.Sprintf("prop_req_%d_%d", seed, seq)
					knownIDs = append(knownIDs, reqID)
				}
				raw := fmt.Sprintf(`{"contribution":%q,"request_id":%q,"args":{"record_id":"contact","fields":["phone"]}}`, plaintextTool, reqID)
				res, err := app.commitDraft(t.Context(), json.RawMessage(raw))
				if isExpired() {
					locked = true
					lastActive = time.Time{}
					cov.autoLocks++
				}
				switch {
				case locked:
					var rpc *ext.Error
					if !errors.As(err, &rpc) || rpc.Code != "locked" {
						t.Fatalf("seed %d step %d locked reveal = (%v, %v), want locked", seed, step, res, err)
					}
					cov.lockedReject++
				case consumed[reqID]:
					var rpc *ext.Error
					if !errors.As(err, &rpc) || rpc.Code != "replay" {
						t.Fatalf("seed %d step %d replayed reveal %q across lifecycle = (%v, %v), want replay", seed, step, reqID, res, err)
					}
					cov.replays++
				case phoneL3:
					var rpc *ext.Error
					if !errors.As(err, &rpc) || rpc.Code != "forbidden" {
						t.Fatalf("seed %d step %d L3 reveal = (%v, %v), want forbidden", seed, step, res, err)
					}
					cov.l3Rejects++
				default:
					if err != nil || res.(wire.MCPToolCallResult).Text != "13812345678" {
						t.Fatalf("seed %d step %d valid reveal = (%v, %v), want plaintext", seed, step, res, err)
					}
					consumed[reqID] = true
					if mode == store.KeyModePassphrase {
						lastActive = now
					}
					cov.reveals++
				}

			case 1: // manual lockNow
				ok := app.lockNow()
				if mode == store.KeyModePassphrase && !locked {
					if !ok {
						t.Fatalf("seed %d step %d lockNow returned false while unlocked", seed, step)
					}
					locked = true
					lastActive = time.Time{}
					cov.lockUnlocks++
				} else if ok {
					t.Fatalf("seed %d step %d lockNow returned true in mode=%v locked=%v", seed, step, mode, locked)
				}

			case 2: // unlock
				if mode == store.KeyModePassphrase && locked {
					if _, err := app.unlock(pass); err != nil {
						t.Fatalf("seed %d step %d unlock failed: %v", seed, step, err)
					}
					locked = false
					lastActive = now
				}

			case 3: // advance clock past idle timeout
				now = now.Add(idleLockTimeout + time.Second)

			case 4: // reload
				app.reload(t.Context())
				if mode == store.KeyModePassphrase {
					locked = true
					lastActive = time.Time{}
				}
				cov.reloads++

			case 5: // enable or change passphrase
				if isExpired() {
					_, _ = app.snapshot()
					locked = true
					lastActive = time.Time{}
					cov.autoLocks++
					continue
				}
				if mode == store.KeyModeVaultKey {
					if err := app.enablePassphrase(pass1); err != nil {
						t.Fatalf("seed %d step %d enablePassphrase: %v", seed, step, err)
					}
					mode = store.KeyModePassphrase
					pass = pass1
					locked = false
					lastActive = now
					version++
					cov.rotations++
				} else if !locked {
					nextPass := pass2
					if pass == pass2 {
						nextPass = pass1
					}
					if err := app.changePassphrase(pass, nextPass); err != nil {
						t.Fatalf("seed %d step %d changePassphrase: %v", seed, step, err)
					}
					pass = nextPass
					lastActive = now
					version++
					cov.rotations++
				}

			case 6: // disable passphrase
				if mode == store.KeyModePassphrase && !locked && !isExpired() {
					if err := app.disablePassphrase(t.Context(), pass); err != nil {
						t.Fatalf("seed %d step %d disablePassphrase: %v", seed, step, err)
					}
					mode = store.KeyModeVaultKey
					pass = ""
					locked = false
					lastActive = time.Time{}
					version++
					cov.rotations++
				}

			case 7: // toggle L2 <-> L3
				if !locked && !isExpired() {
					open, _ := app.snapshot()
					target := vault.L3
					if phoneL3 {
						target = vault.L2
					}
					nextVer, err := open.service.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{
						RecordID: "contact", FieldKey: "phone", Level: target,
					})
					if err != nil {
						t.Fatalf("seed %d step %d SetSensitivity: %v", seed, step, err)
					}
					version = nextVer
					phoneL3 = target == vault.L3
				}
			}
		}
	}

	t.Logf("lifecycle reveal coverage: %+v", cov)
	if cov.reveals < seeds || cov.replays < seeds || cov.lockUnlocks < seeds || cov.autoLocks < seeds || cov.reloads < seeds || cov.rotations < seeds || cov.l3Rejects < seeds || cov.lockedReject < seeds {
		t.Fatalf("insufficient anti-vacuity coverage across lifecycle transitions: %+v", cov)
	}
}
