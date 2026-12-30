package healthclaim

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func TestDomainRules(t *testing.T) { domainrules.Check(t) }

// Several requests may commit one takeover: one after the other, or one while another is on its way. The program starts as
// often as the ownership moved, so at most once, and only for the request that moved it: not for a replay, and not for a
// request that failed, also when another has finished the takeover. The switch turns on, the flags and tools are reported
// again and the program starts, in that order, also when the caller has gone.
func TestCommitRapid(t *testing.T) {
	broken := errors.New("claim failed")
	rapid.Check(t, func(rt *rapid.T) {
		claimed, moves, starts := false, 0, 0
		var request func(overtaken bool)
		request = func(overtaken bool) {
			fails, gone := rapid.Bool().Draw(rt, "claim fails"), rapid.Bool().Draw(rt, "caller gone")
			saveFails := rapid.Bool().Draw(rt, "save fails")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var steps []string
			moved, logged := false, 0
			step := func(ctx context.Context, name string) {
				if ctx.Err() != nil {
					rt.Fatalf("%s got a canceled context", name)
				}
				steps = append(steps, name)
			}
			tell := func(name string) func() { return func() { steps = append(steps, name) } }
			authority, guidance, err := Commit(ctx, "health", func(context.Context) (db.HealthAuthority, bool, error) {
				if overtaken {
					request(false) // verified as well, and first to commit
				}
				if gone {
					cancel()
				}
				if fails {
					return db.HealthAuthority{Epoch: 7}, false, broken
				}
				if moved = !claimed; moved {
					claimed = true
					moves++
				}
				return db.HealthAuthority{Epoch: 7}, moved, nil
			}, func(ctx context.Context, module string) error {
				step(ctx, "enable "+module)
				if saveFails {
					return errors.New("switch unsaved")
				}
				return nil
			}, func(string, ...any) { logged++ }, func(ctx context.Context) []string {
				step(ctx, "start")
				starts++
				return []string{"starting"}
			}, tell("flags"), nil, tell("tools"))

			var want []string
			if moved {
				want = []string{"enable health", "flags", "tools", "start"}
			}
			if !slices.Equal(steps, want) || (len(guidance) == 1) != moved || (logged == 1) != (moved && saveFails) {
				rt.Fatalf("steps = %v, want %v, guidance %v, %d logged", steps, want, guidance, logged)
			}
			if authority.Epoch != 7 || errors.Is(err, broken) != fails || (err != nil) != fails {
				rt.Fatalf("authority %+v, error %v", authority, err)
			}
		}
		for range rapid.IntRange(1, 4).Draw(rt, "requests") {
			request(rapid.Bool().Draw(rt, "another commits first"))
		}
		if starts != moves || moves > 1 || claimed != (moves == 1) {
			rt.Fatalf("%d starts for %d moves of the ownership", starts, moves)
		}
	})
}
