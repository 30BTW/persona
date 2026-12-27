package github

import (
	"context"
	"math/rand/v2"
	"testing"
)

// authModel is the bounded oracle for Account's credential generation and
// identity epoch. Each step drives the real Account and compares its exported
// state with the modeled transition, so a stale generation can never be adopted
// or a credential rotation for the same login advance the identity epoch.
type authModel struct {
	source string
	gen    uint64
	epoch  uint64
	login  string
	host   string
	known  bool
}

func TestAccountGenerationSeededModel(t *testing.T) {
	const seed = 338
	rng := rand.New(rand.NewPCG(seed, 0))
	logins := []string{"alice", "Bob", "carol", ""}
	hosts := []string{"github.com", "GITHUB.COM", "code.example.org"}

	sources := []AuthSource{
		{Source: SourceDevice},
		{Source: SourceMachine, Machine: "box-a"},
		{Source: SourceMachine, Machine: "box-b"},
	}

	var a Account
	m := authModel{source: a.Source()}
	compare := func(step int) {
		t.Helper()
		if a.Generation() != m.gen || a.Epoch() != m.epoch || a.Login() != m.login || a.Known() != m.known ||
			a.Source() != m.source {
			t.Fatalf("step %d: account = gen %d epoch %d login %q known %v source %q; model = gen %d epoch %d login %q known %v source %q",
				step, a.Generation(), a.Epoch(), a.Login(), a.Known(), a.Source(),
				m.gen, m.epoch, m.login, m.known, m.source)
		}
	}

	for step := 0; step < 3000; step++ {
		switch rng.IntN(5) {
		case 0: // choose a source: generation advances, identity epoch stays
			src := sources[rng.IntN(len(sources))]
			a.Choose(src)
			m.source = src.Source
			m.gen++
			m.known = false
		case 1: // rotate the credential in place
			a.Replace("token-" + string(rune('a'+rng.IntN(3))))
			m.gen++
			m.known = false
		case 2, 3: // identify: mostly the current generation, sometimes a stale one
			gen := a.Generation()
			if rng.IntN(5) == 0 && gen > 0 {
				gen--
			}
			login := logins[rng.IntN(len(logins))]
			host := hosts[rng.IntN(len(hosts))]
			beforeEpoch, beforeLogin, beforeHost, beforeKnown := a.Epoch(), a.Login(), Host(a.host), a.Known()
			ok := a.Adopt(gen, login, host)

			wantOK := gen == a.Generation() && login != ""
			if ok != wantOK {
				t.Fatalf("step %d: Adopt(gen=%d, login=%q) = %v, want %v", step, gen, login, ok, wantOK)
			}
			if !ok {
				if a.Epoch() != beforeEpoch || a.Login() != beforeLogin || Host(a.host) != beforeHost || a.Known() != beforeKnown {
					t.Fatalf("step %d: stale Adopt mutated account", step)
				}
				continue
			}
			if m.login != "" && !SameAccount(m.login, login) || m.login != "" && Host(m.host) != Host(host) {
				m.epoch++
			}
			m.login, m.host, m.known = login, Host(host), true
		case 4: // bind an epoch to a context; a second binding keeps the first
			epoch := a.Epoch() + uint64(rng.IntN(4))
			ctx := AsEpoch(context.Background(), epoch)
			ctx2 := AsEpoch(ctx, epoch+99)
			got, bound := BoundEpoch(ctx2)
			if !bound || got != epoch {
				t.Fatalf("step %d: epoch binding = (%d,%v), want (%d,true)", step, got, bound, epoch)
			}
		}
		compare(step)
	}
}

// TestResolveAcrossSeededAccountChanges drives Resolve while a competing source
// switch advances the generation between the current read and identification.
// Every successful answer must belong to the latest generation; a stale /user
// answer is rejected and retried rather than adopting the prior account.
func TestResolveAcrossSeededAccountChanges(t *testing.T) {
	rng := rand.New(rand.NewPCG(43961, 0))
	for step := 0; step < 200; step++ {
		a := NewAccount(DefaultSource("box"))
		a.Replace("tok-0")
		a.Adopt(a.Generation(), "alice", "github.com")
		switches := 0
		didSwitch := false
		current := func(context.Context) (Account, error) { return a, nil }
		identify := func(_ context.Context, c Account) (Account, error) {
			if c.Generation() != a.Generation() {
				return Account{}, ErrAccountChanged
			}
			if !didSwitch && rng.IntN(2) == 0 {
				// One concurrent sign-in changes the credential before adoption; the
				// retry must read the new generation and never keep the old token.
				didSwitch = true
				switches++
				a.Choose(AuthSource{Source: SourceDevice})
				a.Replace("tok-new")
				return Account{}, ErrAccountChanged
			}
			if !a.Adopt(c.Generation(), "bob", "github.com") {
				return Account{}, ErrAccountChanged
			}
			return a, nil
		}
		got, err := Resolve(context.Background(), false, Ask, current, identify)
		if err != nil {
			t.Fatalf("step %d: unexpected error %v", step, err)
		}
		if got.Generation() != a.Generation() || got.Token() != a.Token() {
			t.Fatalf("step %d: resolved gen %d token %q, want gen %d token %q (switches=%d)",
				step, got.Generation(), got.Token(), a.Generation(), a.Token(), switches)
		}
	}
}
