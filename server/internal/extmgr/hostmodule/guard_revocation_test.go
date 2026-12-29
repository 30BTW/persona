package hostmodule_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	contract "github.com/nwverse/persona/server/internal/extension/hostmodule"
	guard "github.com/nwverse/persona/server/internal/extmgr/hostmodule"
	"pgregory.net/rapid"
)

type hookAudit struct {
	onRecord func(contract.Event) error
}

func (a hookAudit) RecordHostModuleCall(_ context.Context, event contract.Event) error {
	if a.onRecord != nil {
		return a.onRecord(event)
	}
	return nil
}

func TestInvokeRefusesExecutionWhenRevokedOrDisabledDuringAudit(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(g *guard.Guard)
	}{
		{
			name:   "revoke_same_permission",
			mutate: func(g *guard.Guard) { g.Revoke("fixture", "storage.read") },
		},
		{
			name:   "revoke_sibling_permission",
			mutate: func(g *guard.Guard) { g.Revoke("fixture", "storage.write") },
		},
		{
			name:   "disable_extension",
			mutate: func(g *guard.Guard) { g.Disable("fixture") },
		},
		{
			name:   "disable_guard",
			mutate: func(g *guard.Guard) { g.SetEnabled(false) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Run multiple tight iterations so async context.AfterFunc scheduling cannot hide a race.
			for i := range 32 {
				var g *guard.Guard
				audit := hookAudit{
					onRecord: func(ev contract.Event) error {
						if ev.Decision == contract.DecisionAllowed {
							tc.mutate(g)
						}
						return nil
					},
				}
				g = enabledGuard(t, audit)
				gen := enableFixture(t, g, "storage.read", "storage.write")

				var calls atomic.Int64
				err := g.Invoke(t.Context(), fixtureContext(gen, "audit-race", "storage.read"), func(context.Context) error {
					calls.Add(1)
					return nil
				})
				if calls.Load() != 0 {
					t.Fatalf("iter %d: executor ran %d time(s) after synchronous %s during audit (err=%v)", i, calls.Load(), tc.name, err)
				}
				if !errors.Is(err, guard.ErrRevoked) {
					t.Fatalf("iter %d: Invoke() err = %v, want ErrRevoked", i, err)
				}
			}
		})
	}
}

func TestInvokeReportsErrRevokedWhenSiblingPermissionRevokedDuringFastExecutor(t *testing.T) {
	for i := range 32 {
		g := enabledGuard(t, nil)
		gen := enableFixture(t, g, "storage.read", "storage.write")

		err := g.Invoke(t.Context(), fixtureContext(gen, "sibling-revoke", "storage.read"), func(context.Context) error {
			// Revoke a sibling permission in the same generation and return immediately before
			// context.AfterFunc's goroutine has a chance to run.
			g.Revoke("fixture", "storage.write")
			return nil
		})
		if !errors.Is(err, guard.ErrRevoked) {
			t.Fatalf("iter %d: Invoke() returned %v after grant snapshot was revoked during execution, want ErrRevoked", i, err)
		}
	}
}

func TestRapidGuardSyncRevocationInvariants(t *testing.T) {
	perms := []contract.Permission{"storage.read", "storage.write", "kb.read"}
	rapid.Check(t, func(rt *rapid.T) {
		var auditAction func()
		g := guard.NewGuard(hookAudit{
			onRecord: func(ev contract.Event) error {
				if ev.Decision == contract.DecisionAllowed && auditAction != nil {
					fn := auditAction
					auditAction = nil
					fn()
				}
				return nil
			},
		})
		g.SetEnabled(true)
		defer g.SetEnabled(false)

		gen, err := g.Enable("fixture", perms...)
		if err != nil {
			rt.Fatal(err)
		}
		activePerms := map[contract.Permission]bool{
			"storage.read":  true,
			"storage.write": true,
			"kb.read":       true,
		}
		enabled := true
		guardOn := true

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			switch op {
			case 0: // re-enable with fresh subset of permissions
				if !guardOn {
					g.SetEnabled(true)
					guardOn = true
				}
				var next []contract.Permission
				nextSet := map[contract.Permission]bool{}
				for _, p := range perms {
					if rapid.Bool().Draw(rt, "grant_"+string(p)) {
						next = append(next, p)
						nextSet[p] = true
					}
				}
				newGen, err := g.Enable("fixture", next...)
				if err != nil {
					rt.Fatalf("Enable failed: %v", err)
				}
				if newGen <= gen {
					rt.Fatalf("Enable did not advance generation: prev=%d next=%d", gen, newGen)
				}
				gen = newGen
				activePerms = nextSet
				enabled = true

			case 1: // invoke normally and verify exact admission semantics
				p := perms[rapid.IntRange(0, len(perms)-1).Draw(rt, "perm")]
				var ran bool
				err := g.Invoke(context.Background(), fixtureContext(gen, "normal", p), func(context.Context) error {
					ran = true
					return nil
				})
				wantOK := guardOn && enabled && activePerms[p]
				if wantOK && (err != nil || !ran) {
					rt.Fatalf("expected allowed Invoke for %s: err=%v ran=%v", p, err, ran)
				}
				if !wantOK && (err == nil || ran) {
					rt.Fatalf("denied Invoke for %s should not run: err=%v ran=%v", p, err, ran)
				}

			case 2: // invoke with synchronous revocation/disable during audit: fn MUST NEVER run
				if !guardOn || !enabled || len(activePerms) == 0 {
					continue
				}
				var p contract.Permission
				for k := range activePerms {
					p = k
					break
				}
				kind := rapid.IntRange(0, 2).Draw(rt, "audit_mut")
				auditAction = func() {
					switch kind {
					case 0:
						g.Revoke("fixture", p)
						delete(activePerms, p)
					case 1:
						g.Disable("fixture")
						enabled = false
						activePerms = map[contract.Permission]bool{}
					case 2:
						g.SetEnabled(false)
						guardOn = false
						enabled = false
						activePerms = map[contract.Permission]bool{}
					}
				}
				var ran bool
				err := g.Invoke(context.Background(), fixtureContext(gen, "audit-revoke", p), func(context.Context) error {
					ran = true
					return nil
				})
				if ran {
					rt.Fatalf("executor ran after synchronous mutation %d during audit", kind)
				}
				if !errors.Is(err, guard.ErrRevoked) {
					rt.Fatalf("Invoke after audit mutation %d returned %v, want ErrRevoked", kind, err)
				}

			case 3: // invoke with synchronous revocation of any active permission inside fn: MUST return ErrRevoked
				if !guardOn || !enabled || len(activePerms) == 0 {
					continue
				}
				var callPerm, revokePerm contract.Permission
				for k := range activePerms {
					if callPerm == "" {
						callPerm = k
					}
					revokePerm = k
				}
				err := g.Invoke(context.Background(), fixtureContext(gen, "exec-revoke", callPerm), func(context.Context) error {
					g.Revoke("fixture", revokePerm)
					delete(activePerms, revokePerm)
					return nil
				})
				if !errors.Is(err, guard.ErrRevoked) {
					rt.Fatalf("Invoke returned %v after revoking %s during %s execution, want ErrRevoked", err, revokePerm, callPerm)
				}

			case 4: // disable extension
				g.Disable("fixture")
				enabled = false
				activePerms = map[contract.Permission]bool{}

			case 5: // toggle guard off
				g.SetEnabled(false)
				guardOn = false
				enabled = false
				activePerms = map[contract.Permission]bool{}
			}
		}
	})
}
