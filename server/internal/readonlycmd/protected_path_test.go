package readonlycmd

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestProtectedPathArgumentLiteralForms(t *testing.T) {
	denied := []string{
		"/etc/passwd",
		"/proc/self/environ",
		"/dev/null",
		"/root/.ssh/id_rsa",
		".ssh/config",
		".aws/credentials",
		".env",
		"id_rsa",
		"hub.json",
		".persona/hub.json",
		"file:///etc/passwd",
		"file:///proc/self/environ",
		"file://localhost/etc/passwd",
		"file://localhost/.ssh/id_rsa",
		"--file=file://localhost/etc/passwd",
		// A path attached to a later short option inside a getopt cluster.
		"-vf.ssh/keys",
		"-x.env",
		"--file=.aws/credentials",
		"--config=hub.json",
		"~root",
		"~root/.ssh/id_rsa",
		"~nobody/notes.txt",
	}
	for _, arg := range denied {
		t.Run("deny/"+arg, func(t *testing.T) {
			if !HasProtectedPathArgument(arg) {
				t.Fatalf("HasProtectedPathArgument(%q) = false, want true", arg)
			}
		})
	}

	allowed := []string{
		"report.csv",
		"sub/notes.txt",
		"docs/README.md",
		"--format json",
		"--output=json",
		"-o json",
		"-owide",
		"--filter=ready",
		"~",
		"~/notes.txt",
	}
	for _, arg := range allowed {
		t.Run("allow/"+arg, func(t *testing.T) {
			if HasProtectedPathArgument(arg) {
				t.Fatalf("HasProtectedPathArgument(%q) = true, want false", arg)
			}
		})
	}
}

// TestRapidProtectedPathConstructedGrammar feeds independently constructed
// protected-path shapes (absolute system/credential paths, file URLs with empty
// or localhost hosts, and paths attached inside short-option clusters) and
// requires detection. The grammar is built from security categories rather than
// the implementation branches, so it is a counterexample invariant.
func TestRapidProtectedPathConstructedGrammar(t *testing.T) {
	systemPaths := []string{
		"/etc/passwd",
		"/proc/1/environ",
		"/dev/null",
		"/sys/kernel/debug",
		"/private/etc/passwd",
	}
	credentialPaths := []string{
		".ssh/config",
		".aws/credentials",
		".env",
		"id_rsa",
		".persona/hub.json",
		".lark-cli/profile",
	}
	hosts := []string{"", "localhost"}
	clusters := []string{"-f", "-vf", "-x", "-abc"}
	optionPrefixes := []string{"", "--file=", "--config=", "-f"}

	rapid.Check(t, func(rt *rapid.T) {
		category := rapid.IntRange(0, 3).Draw(rt, "category")
		var arg string
		switch category {
		case 0:
			p := rapid.SampledFrom(systemPaths).Draw(rt, "system-path")
			arg = rapid.SampledFrom(optionPrefixes).Draw(rt, "prefix") + p
		case 1:
			p := rapid.SampledFrom(credentialPaths).Draw(rt, "credential-path")
			arg = rapid.SampledFrom(optionPrefixes).Draw(rt, "prefix") + p
		case 2:
			host := rapid.SampledFrom(hosts).Draw(rt, "host")
			p := rapid.SampledFrom(append(append([]string{}, systemPaths...), credentialPaths...)).Draw(rt, "url-path")
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			arg = "file://" + host + p
		default:
			cluster := rapid.SampledFrom(clusters).Draw(rt, "cluster")
			p := rapid.SampledFrom(append(append([]string{}, credentialPaths...), systemPaths...)).Draw(rt, "attached-path")
			arg = cluster + p
		}
		if !HasProtectedPathArgument(arg) {
			rt.Fatalf("constructed protected operand %q was not detected", arg)
		}
	})
}

// TestRapidOrdinaryPathGrammar keeps the scanner from over-blocking ordinary
// workspace words, output formats and attached format values.
func TestRapidOrdinaryPathGrammar(t *testing.T) {
	segments := []string{"src", "docs", "app", "sub", "main.go", "README.md", "report.csv", "notes.txt"}
	flags := []string{"--format", "--filter", "--config", "-o", "--output"}
	values := []string{"json", "yaml", "table", "wide", "text", "ready"}
	rapid.Check(t, func(rt *rapid.T) {
		choice := rapid.IntRange(0, 2).Draw(rt, "shape")
		var arg string
		switch choice {
		case 0:
			arg = rapid.SampledFrom(segments).Draw(rt, "segment") + "/" + rapid.SampledFrom(segments).Draw(rt, "leaf")
		case 1:
			arg = rapid.SampledFrom(flags).Draw(rt, "flag") + " " + rapid.SampledFrom(values).Draw(rt, "value")
		default:
			arg = rapid.SampledFrom([]string{"-ojson", "-owide", "--format=json", "--output=table"}).Draw(rt, "attached")
		}
		if HasProtectedPathArgument(arg) {
			rt.Fatalf("ordinary operand %q was flagged protected", arg)
		}
	})
}

// TestShortOptionClusterScanAllocationBound feeds a near-16 KiB single-dash
// argument and requires the scan to stay linear: the former suffix expansion
// copied roughly 128 MiB per call.
func TestShortOptionClusterScanAllocationBound(t *testing.T) {
	large := "-" + strings.Repeat("a", 16<<10)
	if HasProtectedPathArgument(large) {
		t.Fatal("ordinary long short-option argument was flagged protected")
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	const runs = 5
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		if HasProtectedPathArgument(large) {
			t.Fatal("ordinary long short-option argument was flagged protected")
		}
	}
	runtime.ReadMemStats(&after)
	if per := (after.TotalAlloc - before.TotalAlloc) / runs; per > 1<<20 {
		t.Fatalf("scanning a %d-byte short-option argument allocated %d bytes per call, want at most %d", len(large), per, 1<<20)
	}
	if !HasProtectedPathArgument("-" + strings.Repeat("a", 16<<10) + "/etc/passwd") {
		t.Fatal("protected path after a long option run was not detected")
	}
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	policy := scope{root: root}
	runtime.ReadMemStats(&before)
	for range runs {
		if !policy.externalArgsTouchProtected([]string{"demo-cli", "show", large}, root) {
			t.Fatal("over-budget long short-option argument must fail closed")
		}
	}
	runtime.ReadMemStats(&after)
	if per := (after.TotalAlloc - before.TotalAlloc) / runs; per > 1<<20 {
		t.Fatalf("external screening of a %d-byte short-option argument allocated %d bytes per call, want at most %d", len(large), per, 1<<20)
	}
}

// TestRapidShortOptionClusterProtectedInvariant draws attached short-option
// values under variable option runs; protected values must be detected and
// ordinary values must not be flagged.
func TestRapidShortOptionClusterProtectedInvariant(t *testing.T) {
	protectedValues := []string{
		".ssh/config", ".aws/credentials", ".env", ".env.local", "id_rsa",
		"/etc/passwd", "/root/.ssh/id_rsa", ".persona/hub.json", ".config/gh/hosts.yml",
		"/proc/self/environ",
	}
	ordinaryValues := []string{"json", "wide", "notes.txt", "README.md", "v1.0..v2.0"}
	rapid.Check(t, func(rt *rapid.T) {
		prefix := "-" + rapid.StringMatching(`[a-z]{1,4}`).Draw(rt, "options")
		if rapid.Bool().Draw(rt, "protected") {
			value := rapid.SampledFrom(protectedValues).Draw(rt, "protected-value")
			arg := prefix + value
			if !HasProtectedPathArgument(arg) {
				rt.Fatalf("attached protected value %q was not detected", arg)
			}
			return
		}
		value := rapid.SampledFrom(ordinaryValues).Draw(rt, "ordinary-value")
		arg := prefix + value
		if HasProtectedPathArgument(arg) {
			rt.Fatalf("ordinary attached value %q was flagged protected", arg)
		}
	})
}
