package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

const claimTestBase = "/api/v1/extensions/health"

// claimHub is a real manager whose installed Health extension is the real program, with its records in PostgreSQL.
type claimHub struct {
	*claimTest
	manager *extmgr.Manager
	service *healthhost.MigrationService
	pkg     string
}

type claimHubOptions struct {
	development bool // a locally built package, which works without a claim
	moduleOff   bool
	enable      error         // what saving the module's switch answers
	unread      bool          // the package is from a market that cannot be read
	verified    chan struct{} // gets one for each request that is about to commit, which then waits for commit
	commit      chan struct{}
	wait        time.Duration // how long a claim waits for the program; 0: a minute
}

// pausedClaims holds each request between its verification and its commit.
type pausedClaims struct {
	*healthhost.MigrationService
	verified, commit chan struct{}
}

func (c pausedClaims) Claim(ctx context.Context, id string, digest [32]byte) (db.HealthAuthority, bool, error) {
	c.verified <- struct{}{}
	<-c.commit
	return c.MigrationService.Claim(ctx, id, digest)
}

func newClaimHub(t *testing.T, o claimHubOptions) *claimHub {
	t.Helper()
	official, first, threshold := extension.Official, host.RestartFirst, host.CrashBreakerThreshold
	extension.Official = extension.OfficialMarket{Spec: "github:example/plugins", SigningKey: "ed25519:test"}
	host.RestartFirst, host.CrashBreakerThreshold = 50*time.Millisecond, 2
	t.Cleanup(func() { extension.Official, host.RestartFirst, host.CrashBreakerThreshold = official, first, threshold })

	h := &claimHub{claimTest: newClaimTest(t)}
	h.seed(20, 100, 10)
	raw, err := os.ReadFile("../../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	full, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	h.change(func(r *extension.Record) {
		r.Version, r.Manifest, r.Granted, r.GrantedDigest = full.Version, raw, full.Permissions, extension.Digest(full)
		if !o.development {
			r.Origin, r.MarketKey = extension.MarketOrigin("official", healthhost.ProviderID), extension.Official.SigningKey
		}
	})
	state, err := json.Marshal(storage.NewState())
	if err != nil {
		t.Fatal(err)
	}
	h.exec(`UPDATE extension_storage_spaces SET state=$2 WHERE id=$1`, claimTestSpace, state)
	if !o.unread {
		if err := h.db.PutExtensionMarket(t.Context(), extension.MarketRecord{ID: "official", Spec: extension.Official.Spec, AddedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.db.PutSetting(t.Context(), "extension_sandbox", json.RawMessage(`{"seeded":true,"on":{"health":false}}`)); err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp("", "hc-") // short: sockets live under it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	h.pkg = filepath.Join(home, "extensions", "installed", "health", full.Version)
	command, _ := full.Runtime.Command.For(runtime.GOOS + "-" + runtime.GOARCH)
	// With "fails" or "hangs" beside it the program does not come up. The converter, which has an argument, always does.
	h.write(command, fmt.Sprintf("#!/bin/sh\ncd '%s'\nif [ $# = 0 ]; then [ -e fails ] && exit 1; [ -e hangs ] && exec sleep 600; fi\nexec '%s' \"$@\"\n", h.pkg, h.binary))
	h.write(extension.ManifestFile, string(raw))

	modules := moduleswitch.Set{}
	if o.moduleOff {
		modules = moduleswitch.Off(healthhost.ProviderID)
	}
	source := &healthMigrationManagerForwarder{current: &h.manager}
	wait := o.wait
	if wait == 0 {
		wait = time.Minute
	}
	if h.service, err = healthhost.NewMigrationService("health-claim-managerhost", h.db, healthMigrationInspector{source: source},
		&healthMigrationConverter{start: func(ctx context.Context, target db.HealthMigrationTarget) (healthMigrationProcess, error) {
			return source.StartOfflineMigrationConverter(ctx, target, "", "")
		}}, healthMigrationDrain{source: source}, healthhost.WithMigrationTriggerEnabled(), healthhost.WithMigrationDrainTimeout(wait)); err != nil {
		t.Fatal(err)
	}
	var claims extmgr.ClaimMigrationService = h.service
	if o.commit != nil {
		claims = pausedClaims{h.service, o.verified, o.commit}
	}
	h.manager = extmgr.New(extmgr.Options{Dir: home, Store: h.db, ManagerID: "health-claim-managerhost", HubURL: "http://127.0.0.1:9", Modules: modules,
		Config: &extmgr.Config{Listen: ":18660", Token: "test"}, Lang: func() i18n.Lang { return i18n.En }, Logf: func(string, ...any) {},
		ClaimedModule: healthhost.ClaimedModule(h.db), ClaimMigration: claims,
		EnableModule: func(context.Context, string) error {
			if o.enable == nil {
				h.manager.SyncModules(moduleswitch.Set{})
			}
			return o.enable
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.manager.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-h.manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}
	return h
}

func (h *claimHub) write(name, text string) {
	h.Helper()
	path := filepath.Join(h.pkg, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		h.Fatal(err)
	}
}

func (h *claimHub) call(method, path string, body, out any) int {
	h.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	r.Header.Set(extwire.HeaderRole, "full")
	r.Header.Set(extwire.HeaderOwner, "1")
	w := httptest.NewRecorder()
	h.manager.ServeHTTP(w, r)
	answer, _ := io.ReadAll(w.Body)
	if err := json.Unmarshal(answer, out); err != nil {
		h.Fatalf("%s %s: %d %s", method, path, w.Code, answer)
	}
	return w.Code
}

// until waits for the program to be in state.
func (h *claimHub) until(state string) {
	h.Helper()
	var detail struct{ Status, Error string }
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.After(30 * time.Second); ; {
		if h.call(http.MethodGet, claimTestBase+"/-/", nil, &detail); detail.Status == state {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			h.Fatalf("the program is %s (%s), want %s", detail.Status, detail.Error, state)
		}
	}
}

// undoneOnce leaves an earlier takeover behind that was undone. Its space takes no program until a claim, so the program,
// started again, fails and is given up on.
func (h *claimHub) undoneOnce() {
	h.Helper()
	h.until(host.StateRunning)
	if _, err := h.service.Abort(h.Context(), h.freeze(h.service)); err != nil {
		h.Fatal(err)
	}
	h.restart()
}

func (h *claimHub) restart() {
	h.Helper()
	var out map[string]any
	if code := h.call(http.MethodPost, claimTestBase+"/-/restart", map[string]any{}, &out); code != http.StatusOK {
		h.Fatalf("restart = %d %v", code, out)
	}
	h.until(host.StateError)
	time.Sleep(4 * host.RestartFirst) // sleep-ok: past the next try, so that only a restart starts it again
	h.until(host.StateError)
}

// restarts counts how often the program was started anew, by whom ever.
func (h *claimHub) restarts() int64 {
	h.Helper()
	return h.count(`SELECT count(*) FROM plugin_audit WHERE plugin='health' AND action='restart'`)
}

type claimAnswer struct {
	OK       bool
	Code     string
	Guidance []string
	Claim    struct{ State string }
	Recovery db.HealthMigrationRecoveryManifest
}

// claim is the owner's: the check, then the confirmation of what it found.
func (h *claimHub) claim() (int, claimAnswer) {
	h.Helper()
	var checked struct {
		Preflight healthhost.MigrationPreflightReport
		Blockers  []string
	}
	backup := "?backup_id=backup&backup_digest=sha256:backup&backup_verified=1&backup_protected=1"
	if h.call(http.MethodGet, claimTestBase+"/-/health-claim/preflight"+backup, nil, &checked); !checked.Preflight.OK {
		h.Fatalf("the check failed: %v", checked.Blockers)
	}
	var out claimAnswer
	code := h.call(http.MethodPost, claimTestBase+"/-/health-claim", map[string]any{"preflight_digest": checked.Preflight.Digest,
		"confirmation_token": strings.Repeat("0123456789abcdef", 2), "owner_assurance": "owner-confirmed",
		"backup": healthhost.MigrationBackupEvidence{ID: "backup", Digest: "sha256:backup", Verified: true, Protected: true}}, &out)
	return code, out
}

// The claim is committed whatever becomes of the program: it is started once, and what is left to say about it is said
// beside the success.
func TestHealthClaimIsDoneWhateverTheProgramDoes(t *testing.T) {
	for name, tc := range map[string]struct {
		options  claimHubOptions
		first    bool   // no takeover was tried before, so the program runs until the claim
		mark     string // what the package holds before the claim
		guidance []string
		state    string
	}{
		"it runs":                      {first: true, state: host.StateRunning},
		"it had been given up on":      {state: host.StateRunning},
		"the module was off":           {options: claimHubOptions{moduleOff: true}, state: host.StateRunning},
		"it does not start":            {mark: "fails", guidance: []string{"extension_start_failed"}, state: host.StateError},
		"it is still starting":         {options: claimHubOptions{wait: 2 * time.Second}, mark: "hangs", guidance: []string{"extension_starting"}, state: host.StateStarting},
		"the switch could not be kept": {options: claimHubOptions{moduleOff: true, enable: errors.New("no database")}, guidance: []string{"extension_off"}, state: host.StateError},
	} {
		t.Run(name, func(t *testing.T) {
			h := newClaimHub(t, tc.options)
			if tc.first {
				h.until(host.StateRunning)
			} else {
				h.undoneOnce()
			}
			if tc.mark != "" {
				h.write(tc.mark, "")
			}
			before, starts := h.restarts(), int64(1)
			if slices.Contains(tc.guidance, "extension_off") {
				starts = 0
			}
			code, out := h.claim()
			if code != http.StatusOK || !out.OK || out.Claim.State != db.HealthAuthorityClaimed || !slices.Equal(out.Guidance, tc.guidance) {
				t.Fatalf("claim = %d %+v, want guidance %v", code, out, tc.guidance)
			}
			h.wantAuthority(db.HealthAuthorityClaimed)
			h.until(tc.state)
			if n := h.restarts() - before; n != starts {
				t.Fatalf("the claim started the program %d times, want %d", n, starts)
			}
			if tc.state == host.StateRunning && h.drained() {
				t.Fatal("the program runs and does no work")
			}
		})
	}
}

// Two requests verify the same takeover before either commits it. Both succeed, and the program is started once.
func TestHealthClaimCommittedByTwoRequestsStartsOnce(t *testing.T) {
	o := claimHubOptions{verified: make(chan struct{}), commit: make(chan struct{})}
	h := newClaimHub(t, o)
	h.until(host.StateRunning)
	id := h.freeze(h.service)
	type answer struct {
		code int
		claimAnswer
	}
	answers := make(chan answer, 2)
	for range 2 {
		go func() {
			var a answer
			a.code = h.call(http.MethodPost, claimTestBase+"/-/health-claim/resume", map[string]any{"migration_id": id}, &a.claimAnswer)
			answers <- a
		}()
		select {
		case <-o.verified:
		case a := <-answers:
			t.Fatalf("a request ended before its commit: %+v", a)
		}
	}
	h.wantAuthority(db.HealthAuthorityFrozen)
	before := h.restarts()
	close(o.commit)
	for range 2 {
		if a := <-answers; a.code != http.StatusOK || !a.OK || a.Claim.State != db.HealthAuthorityClaimed || len(a.Guidance) != 0 {
			t.Fatalf("claim = %+v", a)
		}
	}
	if n := h.restarts() - before; n != 1 {
		t.Fatalf("one takeover started the program %d times", n)
	}
	h.until(host.StateRunning)
	if h.drained() {
		t.Fatal("the program runs and does no work")
	}
}

// drained says that the program runs and takes no work.
func (h *claimHub) drained() bool {
	report := h.manager.DrainStatus(h.Context(), []string{healthhost.ProviderID})
	return len(report.Extensions) == 1 && report.Extensions[0].Result.Drained
}

// A claim that is not committed is a failure, and its program is not started.
func TestHealthClaimThatIsNotCommittedFails(t *testing.T) {
	h := newClaimHub(t, claimHubOptions{})
	h.undoneOnce()
	h.exec(`CREATE FUNCTION refuse_claim() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	h.exec(`CREATE TRIGGER refuse_claim BEFORE UPDATE ON health_authority FOR EACH ROW WHEN (NEW.state='CLAIMED') EXECUTE FUNCTION refuse_claim()`)
	defer h.exec(`DROP FUNCTION refuse_claim() CASCADE`)
	before := h.restarts()
	if code, out := h.claim(); code != http.StatusConflict || out.OK || out.Code != "health_claim_failed" || h.restarts() != before {
		t.Fatalf("claim = %d %+v, %d starts", code, out, h.restarts()-before)
	}
	h.wantAuthority(db.HealthAuthorityFrozen)
	h.until(host.StateError)
}

// An undo gives the data back whether the program runs or not, and never starts it. Health stays off with the official one until a claim, and
// the owner is told so, also when the market of the package cannot be read; a development package works again, and is not
// told that.
func TestHealthUndoIsDoneWhateverTheProgramDoes(t *testing.T) {
	for name, tc := range map[string]struct {
		options    claimHubOptions
		withoutRun bool // the freeze that a crash left without its record
		restarted  bool // while frozen
		told       bool
	}{
		"it runs":                              {told: true},
		"it runs, frozen without a run":        {withoutRun: true, told: true},
		"it was restarted":                     {restarted: true, told: true},
		"it was restarted, without a run":      {withoutRun: true, restarted: true, told: true},
		"its market cannot be read, no run":    {options: claimHubOptions{unread: true}, withoutRun: true, told: true},
		"a development package, without a run": {options: claimHubOptions{development: true}, withoutRun: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newClaimHub(t, tc.options)
			h.until(host.StateRunning)
			id := ""
			if !tc.withoutRun {
				id = h.freeze(h.service)
			} else {
				if err := (healthMigrationDrain{source: h.manager}).DrainLegacyHealth(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, _, err := h.db.FreezeHealthMigration(t.Context(), 1, h.target); err != nil {
					t.Fatal(err)
				}
			}
			if tc.restarted {
				h.restart()
			} else if !h.drained() {
				t.Fatal("the program was not drained")
			}
			var out claimAnswer
			before := h.restarts()
			code := h.call(http.MethodPost, claimTestBase+"/-/health-claim/abort", map[string]any{"migration_id": id}, &out)
			if code != http.StatusOK || !out.OK || out.Recovery.AuthorityState != db.HealthAuthorityLegacy || !slices.Equal(out.Guidance, out.Recovery.AllowedDirections) ||
				slices.Contains(out.Guidance, "restore_legacy_module") != tc.told || slices.Contains(out.Guidance, "extension_start_failed") {
				t.Fatalf("undo = %d %+v", code, out)
			}
			h.wantAuthority(db.HealthAuthorityLegacy)
			if n := h.restarts() - before; n != 0 {
				t.Fatalf("the undo started the program %d times", n)
			}
			if !tc.restarted {
				h.until(host.StateRunning)
				if h.drained() {
					t.Fatal("the program was not resumed")
				}
			}
		})
	}
}

type stuckDrain struct{ claimTestDrain }

func (stuckDrain) ResumeLegacyHealth(context.Context) error {
	return errors.New("call /home/me/health.sock: broken pipe")
}

// A program that does not take up its work again is told beside the undo, without the cause.
func TestHealthUndoIsDoneWhenTheProgramDoesNotResume(t *testing.T) {
	f := newClaimTest(t)
	f.seed(1, 1, 1)
	service, err := healthhost.NewMigrationService("health-claim-managerhost", f.db, claimTestTarget{f.installation()}, f.converter, stuckDrain{},
		healthhost.WithMigrationTriggerEnabled())
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := service.Abort(t.Context(), f.freeze(service))
	if want := []string{"restore_legacy_module", "retry_from_new_preflight", "extension_start_failed"}; err != nil || !slices.Equal(manifest.AllowedDirections, want) {
		t.Fatalf("undo = %v, %v; want %v", manifest.AllowedDirections, err, want)
	}
	f.wantAuthority(db.HealthAuthorityLegacy)
}
