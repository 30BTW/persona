package larkcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"pgregory.net/rapid"
)

func TestSendAsUserScopeUsesDotNotationAndCompanionScope(t *testing.T) {
	if SendAsUserScope != "im:message.send_as_user" {
		t.Fatalf("SendAsUserScope = %q, want %q", SendAsUserScope, "im:message.send_as_user")
	}
	if SendAsUserCompanionScope != "im:message" {
		t.Fatalf("SendAsUserCompanionScope = %q, want %q", SendAsUserCompanionScope, "im:message")
	}
	if IsAllowedIncrementalScope("im:message:send_as_user") {
		t.Fatal("colon-separated typo im:message:send_as_user must not be allowlisted")
	}
	if !HasSendAsUserScopes([]string{"im:message", "im:message.send_as_user"}) {
		t.Fatal("HasSendAsUserScopes must return true when both im:message and im:message.send_as_user are granted")
	}
	for _, incomplete := range [][]string{
		nil,
		{"im:message.send_as_user"},
		{"im:message"},
		{"im:message", "im:message:send_as_user"},
		{"im:message:readonly", "im:message.send_as_user"},
	} {
		if HasSendAsUserScopes(incomplete) {
			t.Fatalf("HasSendAsUserScopes(%v) = true, want false", incomplete)
		}
	}
}

func TestAllowedIncrementalScopesReturnsDefensiveCopy(t *testing.T) {
	first := AllowedIncrementalScopes()
	if !slices.Equal(first, []string{SendAsUserScope}) {
		t.Fatalf("AllowedIncrementalScopes() = %v, want [%s]", first, SendAsUserScope)
	}
	first[0] = "tampered:scope"
	second := AllowedIncrementalScopes()
	if !slices.Equal(second, []string{SendAsUserScope}) {
		t.Fatalf("mutating caller slice mutated allowlist: %v", second)
	}
}

func TestResolveLoginScopesDefaultAndAllowlisted(t *testing.T) {
	defNil, err := ResolveLoginScopes(nil)
	if err != nil {
		t.Fatalf("ResolveLoginScopes(nil): %v", err)
	}
	defEmpty, err := ResolveLoginScopes([]string{})
	if err != nil {
		t.Fatalf("ResolveLoginScopes([]): %v", err)
	}
	if !slices.Equal(defNil, ReadAsMeScopes) || !slices.Equal(defEmpty, ReadAsMeScopes) {
		t.Fatalf("default scopes = %v / %v, want %v", defNil, defEmpty, ReadAsMeScopes)
	}
	if slices.Contains(defNil, SendAsUserScope) {
		t.Fatalf("default scopes unexpectedly include %q: %v", SendAsUserScope, defNil)
	}
	// Mutating the returned slice must not alter ReadAsMeScopes.
	defNil[0] = "mutated:scope"
	if ReadAsMeScopes[0] == "mutated:scope" {
		t.Fatal("ResolveLoginScopes aliased ReadAsMeScopes")
	}

	withSend, err := ResolveLoginScopes([]string{SendAsUserScope})
	if err != nil {
		t.Fatalf("ResolveLoginScopes([SendAsUserScope]): %v", err)
	}
	wantWithSend := append(slices.Clone(ReadAsMeScopes), SendAsUserCompanionScope, SendAsUserScope)
	if !slices.Equal(withSend, wantWithSend) {
		t.Fatalf("withSend = %v, want %v", withSend, wantWithSend)
	}

	dedup, err := ResolveLoginScopes([]string{SendAsUserScope, SendAsUserScope})
	if err != nil {
		t.Fatalf("ResolveLoginScopes(duplicate): %v", err)
	}
	if !slices.Equal(dedup, wantWithSend) {
		t.Fatalf("dedup = %v, want %v", dedup, wantWithSend)
	}
}

func TestResolveAndParseLoginScopesRejectDisallowedInputs(t *testing.T) {
	disallowed := []string{
		"",
		" ",
		"\t",
		"\n",
		"im:message:send_as_user",
		" im:message.send_as_user",
		"im:message.send_as_user ",
		"im:message.send_as_user\n",
		"im:message.send_as_user\x00",
		"im:message.send_as_user --domain all",
		"im:message.send_as_user\t--no-wait",
		"im:message.send_as_user;id",
		"$(id)",
		"`id`",
		"--domain",
		"--domain=all",
		"--no-wait",
		"--profile",
		"-a",
		"all",
		"*",
		"offline_access",
		"im:message",
		"im:chat:read",
		"contact:user.base:readonly",
	}

	for _, bad := range disallowed {
		if IsAllowedIncrementalScope(bad) {
			t.Errorf("IsAllowedIncrementalScope(%q) = true, want false", bad)
		}
		if got, err := NormalizeIncrementalScopes([]string{bad}); !errors.Is(err, ErrDisallowedLoginScope) || got != nil {
			t.Errorf("NormalizeIncrementalScopes([%q]) = (%v, %v), want (nil, ErrDisallowedLoginScope)", bad, got, err)
		}
		if got, err := ResolveLoginScopes([]string{bad}); !errors.Is(err, ErrDisallowedLoginScope) || got != nil {
			t.Errorf("ResolveLoginScopes([%q]) = (%v, %v), want (nil, ErrDisallowedLoginScope)", bad, got, err)
		}
		if got, err := ResolveLoginScopes([]string{SendAsUserScope, bad}); !errors.Is(err, ErrDisallowedLoginScope) || got != nil {
			t.Errorf("ResolveLoginScopes([valid, %q]) = (%v, %v), want (nil, ErrDisallowedLoginScope)", bad, got, err)
		}
		if bad != "" {
			if got, err := ParseLoginScopesInput(bad); !errors.Is(err, ErrDisallowedLoginScope) || got != nil {
				t.Errorf("ParseLoginScopesInput(%q) = (%v, %v), want (nil, ErrDisallowedLoginScope)", bad, got, err)
			}
		}
	}

	for _, badRaw := range []string{
		",",
		",,",
		"," + SendAsUserScope,
		SendAsUserScope + ",",
		SendAsUserScope + ",," + SendAsUserScope,
		SendAsUserScope + ",unknown:scope",
		SendAsUserScope + ", " + SendAsUserScope,
	} {
		if got, err := ParseLoginScopesInput(badRaw); !errors.Is(err, ErrDisallowedLoginScope) || got != nil {
			t.Errorf("ParseLoginScopesInput(%q) = (%v, %v), want (nil, ErrDisallowedLoginScope)", badRaw, got, err)
		}
	}

	if got, err := ParseLoginScopesInput(""); err != nil || got != nil {
		t.Fatalf("ParseLoginScopesInput(\"\") = (%v, %v), want (nil, nil)", got, err)
	}
	if got, err := ParseLoginScopesInput(SendAsUserScope); err != nil || !slices.Equal(got, []string{SendAsUserScope}) {
		t.Fatalf("ParseLoginScopesInput(SendAsUserScope) = (%v, %v), want [%s]", got, err, SendAsUserScope)
	}
	if got, err := ParseLoginScopesInput(SendAsUserScope + "," + SendAsUserScope); err != nil || !slices.Equal(got, []string{SendAsUserScope}) {
		t.Fatalf("ParseLoginScopesInput(dup) = (%v, %v), want [%s]", got, err, SendAsUserScope)
	}
}

func TestLoginScopeGateRapidInvariants(t *testing.T) {
	allowedSet := make(map[string]struct{}, len(allowedIncrementalScopes))
	for _, s := range allowedIncrementalScopes {
		allowedSet[s] = struct{}{}
	}
	expandedAllowed := RequiredScopesForIncremental(allowedIncrementalScopes)
	permittedResultSet := make(map[string]struct{}, len(ReadAsMeScopes)+len(expandedAllowed))
	for _, s := range ReadAsMeScopes {
		permittedResultSet[s] = struct{}{}
	}
	for _, s := range expandedAllowed {
		permittedResultSet[s] = struct{}{}
	}

	t.Run("arbitrary non-allowlisted strings and injection payloads are rejected", rapid.MakeCheck(func(t *rapid.T) {
		raw := rapid.String().Draw(t, "raw")
		_, inAllowlist := allowedSet[raw]
		if got := IsAllowedIncrementalScope(raw); got != inAllowlist {
			t.Fatalf("IsAllowedIncrementalScope(%q) = %v, want %v", raw, got, inAllowlist)
		}
		if !inAllowlist {
			if scopes, err := ResolveLoginScopes([]string{raw}); !errors.Is(err, ErrDisallowedLoginScope) || scopes != nil {
				t.Fatalf("ResolveLoginScopes([%q]) = (%v, %v), want ErrDisallowedLoginScope", raw, scopes, err)
			}
			if scopes, err := ResolveLoginScopes([]string{SendAsUserScope, raw}); !errors.Is(err, ErrDisallowedLoginScope) || scopes != nil {
				t.Fatalf("ResolveLoginScopes([allowed, %q]) = (%v, %v), want ErrDisallowedLoginScope", raw, scopes, err)
			}
		}

		// Injection suffixes attached to an allowlisted scope must always fail closed.
		inject := rapid.SampledFrom([]string{
			" ", "\t", "\n", "\r", "\x00", " --domain all", " --no-wait",
			";id", "|cat", "$(id)", ",unknown", ",",
		}).Draw(t, "inject")
		payload := rapid.String().Draw(t, "payload")
		tainted := SendAsUserScope + inject + payload
		if scopes, err := ResolveLoginScopes([]string{tainted}); !errors.Is(err, ErrDisallowedLoginScope) || scopes != nil {
			t.Fatalf("ResolveLoginScopes([%q]) = (%v, %v), want ErrDisallowedLoginScope", tainted, scopes, err)
		}
		if scopes, err := ParseLoginScopesInput(tainted); !errors.Is(err, ErrDisallowedLoginScope) || scopes != nil {
			t.Fatalf("ParseLoginScopesInput(%q) = (%v, %v), want ErrDisallowedLoginScope", tainted, scopes, err)
		}

		// Arbitrary ParseLoginScopesInput strings must only succeed when empty or
		// every comma-separated token is strictly in the allowlist and contains no whitespace/control chars.
		parsed, err := ParseLoginScopesInput(raw)
		if raw == "" {
			if err != nil || parsed != nil {
				t.Fatalf("ParseLoginScopesInput(\"\") = (%v, %v)", parsed, err)
			}
		} else {
			wantOK := true
			for _, r := range raw {
				if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
					wantOK = false
					break
				}
			}
			if wantOK {
				for _, tok := range strings.Split(raw, ",") {
					if _, ok := allowedSet[tok]; !ok {
						wantOK = false
						break
					}
				}
			}
			if wantOK && err != nil {
				t.Fatalf("ParseLoginScopesInput(%q) unexpected error: %v", raw, err)
			}
			if !wantOK && !errors.Is(err, ErrDisallowedLoginScope) {
				t.Fatalf("ParseLoginScopesInput(%q) = (%v, %v), want ErrDisallowedLoginScope", raw, parsed, err)
			}
		}
	}))

	t.Run("valid allowlist subsets are idempotent, deduplicated, and preserve ReadAsMeScopes", rapid.MakeCheck(func(t *rapid.T) {
		extra := rapid.SliceOf(rapid.SampledFrom(AllowedIncrementalScopes())).Draw(t, "extra")
		norm, err := NormalizeIncrementalScopes(extra)
		if err != nil {
			t.Fatalf("NormalizeIncrementalScopes(%v): %v", extra, err)
		}
		normAgain, err := NormalizeIncrementalScopes(norm)
		if err != nil || !slices.Equal(norm, normAgain) {
			t.Fatalf("NormalizeIncrementalScopes not idempotent: %v vs %v (err=%v)", norm, normAgain, err)
		}

		resolved, err := ResolveLoginScopes(extra)
		if err != nil {
			t.Fatalf("ResolveLoginScopes(%v): %v", extra, err)
		}
		// Must always begin with every base read-only scope in order.
		if len(resolved) < len(ReadAsMeScopes) || !slices.Equal(resolved[:len(ReadAsMeScopes)], ReadAsMeScopes) {
			t.Fatalf("resolved %v does not preserve ReadAsMeScopes prefix %v", resolved, ReadAsMeScopes)
		}
		// Must have no duplicates and contain only base + allowlisted scopes.
		seen := make(map[string]struct{}, len(resolved))
		for _, s := range resolved {
			if _, dup := seen[s]; dup {
				t.Fatalf("duplicate scope %q in %v", s, resolved)
			}
			seen[s] = struct{}{}
			if _, ok := permittedResultSet[s]; !ok {
				t.Fatalf("unpermitted scope %q in %v", s, resolved)
			}
		}
		// Merging repeated extra scopes must be idempotent.
		doubled, err := ResolveLoginScopes(append(slices.Clone(extra), extra...))
		if err != nil || !slices.Equal(resolved, doubled) {
			t.Fatalf("ResolveLoginScopes not idempotent on repetition: %v vs %v (err=%v)", resolved, doubled, err)
		}
		// Serialized round-trip via ParseLoginScopesInput must match norm.
		roundTrip, err := ParseLoginScopesInput(strings.Join(extra, ","))
		if err != nil || !slices.Equal(roundTrip, norm) {
			t.Fatalf("ParseLoginScopesInput round-trip = (%v, %v), want %v", roundTrip, err, norm)
		}
	}))
}

func TestStartLoginWithScopesAllowsSendAsUserAndRejectsDisallowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	release := filepath.Join(t.TempDir(), "release")
	t.Setenv("LARKCLI_FAKE_LOGIN_RELEASE", release)
	argsLog := filepath.Join(t.TempDir(), "login.args")
	t.Setenv("LARKCLI_FAKE_LOG", argsLog)
	r := New(fakeConfig(t, "login_wait"))

	// Disallowed scopes must fail closed before spawning any subprocess.
	for _, bad := range [][]string{
		{"im:message:send_as_user"},
		{"--domain", "all"},
		{SendAsUserScope + " --no-wait"},
		{SendAsUserScope, "unknown:scope"},
	} {
		p, err := r.StartLoginWithScopes(context.Background(), bad)
		if !errors.Is(err, ErrDisallowedLoginScope) || p != nil {
			t.Fatalf("StartLoginWithScopes(%v) = (%v, %v), want (nil, ErrDisallowedLoginScope)", bad, p, err)
		}
	}
	if _, statErr := os.Stat(argsLog); !os.IsNotExist(statErr) {
		raw, _ := os.ReadFile(argsLog)
		t.Fatalf("disallowed StartLoginWithScopes spawned lark-cli: %q", string(raw))
	}

	// Default StartLogin must still request only ReadAsMeScopes without send_as_user.
	pDefault, err := r.StartLogin(context.Background())
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	if extra := pDefault.ExtraScopes(); len(extra) != 0 {
		pDefault.Cancel()
		<-pDefault.done
		t.Fatalf("default ExtraScopes = %v, want empty", extra)
	}
	pDefault.Cancel()
	<-pDefault.done
	defaultArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(defaultArgs), SendAsUserScope) {
		t.Fatalf("default StartLogin unexpectedly requested %q: %q", SendAsUserScope, string(defaultArgs))
	}

	// Incremental StartLoginWithScopes must include ReadAsMeScopes + im:message + im:message.send_as_user once.
	pInc, err := r.StartLoginWithScopes(context.Background(), []string{SendAsUserScope, SendAsUserScope})
	if err != nil {
		t.Fatalf("StartLoginWithScopes(SendAsUserScope): %v", err)
	}
	if extra := pInc.ExtraScopes(); !slices.Equal(extra, []string{SendAsUserScope}) {
		pInc.Cancel()
		<-pInc.done
		t.Fatalf("ExtraScopes = %v, want [%s]", extra, SendAsUserScope)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pInc.done:
		if done, pollErr := pInc.Poll(); !done || pollErr != nil {
			t.Fatalf("Poll = (%v, %v), want (true, nil)", done, pollErr)
		}
	case <-time.After(2 * time.Second):
		pInc.Cancel()
		t.Fatal("incremental login process did not finish")
	}

	allArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	incLine := strings.TrimSpace(strings.TrimPrefix(string(allArgs), string(defaultArgs)))
	wantScopeArg := strings.Join(append(slices.Clone(ReadAsMeScopes), SendAsUserCompanionScope, SendAsUserScope), " ")
	if !strings.Contains(incLine, "auth login --scope "+wantScopeArg) ||
		strings.Contains(incLine, "--domain all") ||
		strings.Contains(incLine, "--no-wait") {
		t.Fatalf("incremental login args = %q, want scope %q", incLine, wantScopeArg)
	}
	if strings.Count(incLine, SendAsUserScope) != 1 {
		t.Fatalf("expected deduplicated %q once in %q", SendAsUserScope, incLine)
	}
}
