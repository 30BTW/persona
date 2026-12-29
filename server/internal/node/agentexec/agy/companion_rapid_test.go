package agy_test

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
)

func TestValidRuntimePipeNameProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		token := rapid.StringMatching(`[0-9a-f]{16,64}`).Draw(rt, "validToken")
		valid := agy.RuntimePipePrefix + token
		if !agy.ValidRuntimePipeName(valid) {
			rt.Fatalf("ValidRuntimePipeName(%q) = false, want true", valid)
		}

		// Any extra prefix, suffix, newline, path separator, or uppercase letter must fail.
		corrupt := rapid.SampledFrom([]string{
			valid + "\n",
			valid + "\r",
			valid + "g",
			" " + valid,
			valid + " ",
			strings.ToUpper(valid),
			agy.RuntimePipePrefix + token[:15],
			agy.RuntimePipePrefix + token + strings.Repeat("a", 65-len(token)),
			`\\.\pipe\other-` + token,
		}).Draw(rt, "corrupt")
		if agy.ValidRuntimePipeName(corrupt) {
			rt.Fatalf("ValidRuntimePipeName(%q) = true, want false", corrupt)
		}

		// Arbitrary strings are accepted iff they have exact prefix + 16..64 lowercase hex chars.
		anyStr := rapid.String().Draw(rt, "any")
		want := false
		if tail, ok := strings.CutPrefix(anyStr, agy.RuntimePipePrefix); ok && len(tail) >= 16 && len(tail) <= 64 {
			want = true
			for i := 0; i < len(tail); i++ {
				c := tail[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
					want = false
					break
				}
			}
		}
		if got := agy.ValidRuntimePipeName(anyStr); got != want {
			rt.Fatalf("ValidRuntimePipeName(%q) = %v, want %v", anyStr, got, want)
		}
	})
}

func TestApplyRuntimeEndpointEnvProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Build a base env containing arbitrary mixed-case duplicates of PERSONA_RUNTIME_SOCKET and PERSONA_HOME.
		n := rapid.IntRange(0, 8).Draw(rt, "envLen")
		base := make([]string, 0, n)
		for i := 0; i < n; i++ {
			k := rapid.SampledFrom([]string{
				"PERSONA_RUNTIME_SOCKET",
				"persona_runtime_socket",
				"Persona_Runtime_Socket",
				"PERSONA_HOME",
				"persona_home",
				"OTHER_VAR",
				"PATH",
			}).Draw(rt, "k")
			v := rapid.StringMatching(`[A-Za-z0-9_./\\:-]{0,20}`).Draw(rt, "v")
			base = append(base, k+"="+v)
		}
		dialPath := `\\.\pipe\persona-runtime-` + rapid.StringMatching(`[0-9a-f]{16,32}`).Draw(rt, "pipe")
		dataDir := rapid.StringMatching(`[A-Za-z0-9_./\\:-]{0,20}`).Draw(rt, "dataDir")
		discovery := rapid.Bool().Draw(rt, "discovery")

		out := agy.ApplyRuntimeEndpointEnv(base, dialPath, dataDir, discovery)

		sockCount := 0
		homeCount := 0
		var sockVal, homeVal string
		for _, kv := range out {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			if strings.EqualFold(k, "PERSONA_RUNTIME_SOCKET") {
				sockCount++
				sockVal = v
			}
			if strings.EqualFold(k, "PERSONA_HOME") {
				homeCount++
				homeVal = v
			}
		}
		if sockCount != 1 {
			rt.Fatalf("PERSONA_RUNTIME_SOCKET count = %d, want 1 (out=%v)", sockCount, out)
		}
		if discovery {
			if sockVal != "" {
				rt.Fatalf("discovery mode PERSONA_RUNTIME_SOCKET = %q, want empty", sockVal)
			}
			if dataDir != "" && (homeCount != 1 || homeVal != dataDir) {
				rt.Fatalf("discovery mode PERSONA_HOME count=%d val=%q, want 1/%q", homeCount, homeVal, dataDir)
			}
		} else {
			if sockVal != dialPath {
				rt.Fatalf("pinned mode PERSONA_RUNTIME_SOCKET = %q, want %q", sockVal, dialPath)
			}
		}
	})
}

func TestSocketWatchStateMachineProperties(t *testing.T) {
	origStale, origDisc := agy.StaleSocketGrace, agy.DiscoverySocketGrace
	agy.StaleSocketGrace = time.Hour
	agy.DiscoverySocketGrace = 2 * time.Hour
	defer func() {
		agy.StaleSocketGrace = origStale
		agy.DiscoverySocketGrace = origDisc
	}()

	rapid.Check(t, func(rt *rapid.T) {
		recorded := rapid.SampledFrom([]string{"", `\\.\pipe\persona-runtime-aaaaaaaaaaaaaaaa`, `\\.\pipe\persona-runtime-bbbbbbbbbbbbbbbb`}).Draw(rt, "recorded")
		current := rapid.SampledFrom([]string{"", `\\.\pipe\persona-runtime-aaaaaaaaaaaaaaaa`, `\\.\pipe\persona-runtime-bbbbbbbbbbbbbbbb`}).Draw(rt, "current")
		compDisc := rapid.Bool().Draw(rt, "compDisc")
		hostDisc := rapid.Bool().Draw(rt, "hostDisc")

		w := agy.NewSocketWatch(recorded, current, compDisc, hostDisc)
		defer w.Stop()

		mismatch := recorded != "" && current != "" && recorded != current
		if !mismatch {
			if w.Timer() != nil {
				rt.Fatalf("matched/empty watch armed timer for recorded=%q current=%q", recorded, current)
			}
			if w.Connected() {
				rt.Fatalf("matched/empty watch Connected() = true, want false")
			}
			return
		}

		if w.Timer() == nil {
			rt.Fatalf("mismatched watch did not arm timer")
		}
		wantGrace := agy.StaleSocketGrace
		if compDisc && hostDisc {
			wantGrace = agy.DiscoverySocketGrace
		}
		if w.Grace() != wantGrace {
			rt.Fatalf("Grace() = %s, want %s", w.Grace(), wantGrace)
		}

		// Connected() reports socket change exactly once and disarms the timer.
		if !w.Connected() {
			rt.Fatalf("first Connected() = false, want true")
		}
		if w.Timer() != nil {
			rt.Fatalf("Timer() still non-nil after Connected()")
		}
		if w.Connected() {
			rt.Fatalf("second Connected() = true, want false (idempotent)")
		}
	})
}
