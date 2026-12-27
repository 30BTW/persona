package healthclaim

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

func TestDomainRules(t *testing.T) { domainrules.Check(t) }

// The switch turns on, and the flags and tools are reported again, exactly when the claim is durable: never for an
// attempt that failed or whose outcome cannot be read, and also when only the runtime's start failed after the commit
// or the caller has gone. Every failure reaches the owner.
func TestCommitRapid(t *testing.T) {
	broken, unread, unsaved := errors.New("claim failed"), errors.New("ownership unread"), errors.New("switch unsaved")
	rapid.Check(t, func(rt *rapid.T) {
		state := rapid.SampledFrom([]string{modapi.ModuleOwnershipLegacy, modapi.ModuleOwnershipFrozen, modapi.ModuleOwnershipClaimed, ""}).Draw(rt, "durable state")
		claimFails, readFails := rapid.Bool().Draw(rt, "claim fails"), rapid.Bool().Draw(rt, "read fails")
		saveFails, gone := rapid.Bool().Draw(rt, "save fails"), rapid.Bool().Draw(rt, "caller gone")
		fail := func(on bool, err error) error {
			if on {
				return err
			}
			return nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var steps []string
		tell := func(name string) func() { return func() { steps = append(steps, name) } }
		authority, err := Commit(ctx, "health", func(context.Context) (db.HealthAuthority, error) {
			steps = append(steps, "claim")
			if gone {
				cancel()
			}
			return db.HealthAuthority{State: state, Epoch: 7}, fail(claimFails, broken)
		}, func(ctx context.Context) (modapi.ModuleOwnership, error) {
			return modapi.ModuleOwnership{State: state}, errors.Join(ctx.Err(), fail(readFails, unread))
		}, func(ctx context.Context, module string) error {
			steps = append(steps, "enable "+module)
			return errors.Join(ctx.Err(), fail(saveFails, unsaved))
		}, tell("flags"), nil, tell("tools"))

		durable := state == modapi.ModuleOwnershipClaimed && !readFails
		want := []string{"claim"}
		if durable {
			want = append(want, "enable health", "flags", "tools")
		}
		if !slices.Equal(steps, want) {
			rt.Fatalf("steps = %v, want %v", steps, want)
		}
		if authority.Epoch != 7 || errors.Is(err, broken) != claimFails || errors.Is(err, unread) != readFails ||
			errors.Is(err, unsaved) != (durable && saveFails) || (err != nil) != (claimFails || readFails || durable && saveFails) {
			rt.Fatalf("authority %+v, error %v", authority, err)
		}
	})
}

// The owner is told that Health is claimed and only its switch is missing, not that the claim failed.
func TestCommitNamesTheUnsavedSwitch(t *testing.T) {
	_, err := Commit(t.Context(), "health",
		func(context.Context) (db.HealthAuthority, error) { return db.HealthAuthority{}, nil },
		func(context.Context) (modapi.ModuleOwnership, error) {
			return modapi.ModuleOwnership{State: modapi.ModuleOwnershipClaimed}, nil
		},
		func(context.Context, string) error { return errors.New("no database") })
	if err == nil || !strings.Contains(err.Error(), "health claimed but its switch could not be turned on: no database") {
		t.Fatalf("error = %v", err)
	}
}
