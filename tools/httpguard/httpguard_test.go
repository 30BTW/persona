package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const baselineFilename = "outbound_http_baseline.json"

// Each repository scan reads the same sources with an independent analyzer.
// Bound concurrent syntax trees even on hosts with a high default -parallel;
// scale with available CPUs (capped at 8) so multi-core runners utilize CPU without thrashing.
var extensionScanSlots = func() chan struct{} {
	slots := 4
	if cpus := runtime.GOMAXPROCS(0); cpus >= 8 {
		slots = 8
	}
	return make(chan struct{}, slots)
}()

func parallelExtensionScan(t *testing.T) {
	t.Helper()
	t.Parallel()
	extensionScanSlots <- struct{}{}
	t.Cleanup(func() { <-extensionScanSlots })
}

func TestExtensionsOutboundHTTPGuard(t *testing.T) {
	parallelExtensionScan(t)
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	baseline, err := LoadBaseline(baselineFilename)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}

	if os.Getenv("UPDATE_HTTPGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		// Shrink-only update: refuse to add unlisted files or raise existing counts.
		for file, got := range actual {
			if got > baseline.Files[file] {
				t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, baseline.Files[file], got)
			}
		}
		next := Baseline{
			Description: baseline.Description,
			Files:       actual,
		}
		raw, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		baseline = next
	}

	t.Logf("checked %d non-test Go files under extensions/: %d finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// Migrated extensions must stay completely free of unprotected outbound HTTP usages.
	for _, f := range findings {
		if strings.HasPrefix(f.File, "extensions/search-as-code/") || strings.HasPrefix(f.File, "extensions/mail/") {
			t.Errorf("migrated extension regressed: %s", f.String())
		}
	}

	// If a git base ref already carries the baseline, verify the baseline itself only shrank.
	if prev, ok := loadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := EvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Logf("notice: %s", notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func loadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":tools/httpguard/"+baselineFilename)
	out, err := cmd.Output()
	if err != nil {
		// Baseline did not exist at baseRef (e.g., the PR introducing the ratchet).
		return Baseline{}, false
	}
	var b Baseline
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("parse base baseline at %s: %v", baseRef, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true
}

func TestPlantedUnprotectedOutboundHTTP(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantKinds []FindingKind
	}{
		{
			name: "bare pointer http.Client literal",
			src: `package p
import "net/http"
var c = &http.Client{}
`,
			wantKinds: []FindingKind{KindMissingCheckRedirect},
		},
		{
			name: "http.Client with timeout but no CheckRedirect",
			src: `package p
import (
	"net/http"
	"time"
)
func f() *http.Client { return &http.Client{Timeout: 10 * time.Second} }
`,
			wantKinds: []FindingKind{KindMissingCheckRedirect},
		},
		{
			name: "value http.Client literal without CheckRedirect",
			src: `package p
import "net/http"
func f() http.Client { return http.Client{} }
`,
			wantKinds: []FindingKind{KindMissingCheckRedirect},
		},
		{
			name: "explicit nil CheckRedirect",
			src: `package p
import "net/http"
var c = &http.Client{CheckRedirect: nil}
`,
			wantKinds: []FindingKind{KindMissingCheckRedirect},
		},
		{
			name: "new(http.Client)",
			src: `package p
import "net/http"
var c = new(http.Client)
`,
			wantKinds: []FindingKind{KindMissingCheckRedirect},
		},
		{
			name: "http.DefaultClient",
			src: `package p
import "net/http"
func f(req *http.Request) (*http.Response, error) { return http.DefaultClient.Do(req) }
`,
			wantKinds: []FindingKind{KindDefaultClient},
		},
		{
			name: "http package helpers",
			src: `package p
import (
	"net/http"
	"net/url"
)
func f(u string) {
	_, _ = http.Get(u)
	_, _ = http.Post(u, "text/plain", nil)
	_, _ = http.PostForm(u, url.Values{})
	_, _ = http.Head(u)
}
`,
			wantKinds: []FindingKind{KindDefaultHelper, KindDefaultHelper, KindDefaultHelper, KindDefaultHelper},
		},
		{
			name: "aliased net/http import",
			src: `package p
import nethttp "net/http"
func f(u string) {
	_ = &nethttp.Client{}
	_ = nethttp.DefaultClient
	_, _ = nethttp.Get(u)
}
`,
			wantKinds: []FindingKind{KindMissingCheckRedirect, KindDefaultClient, KindDefaultHelper},
		},
		{
			name: "dot net/http import",
			src: `package p
import . "net/http"
func f(u string) {
	_ = &Client{}
	_ = DefaultClient
	_, _ = Get(u)
}
`,
			wantKinds: []FindingKind{KindMissingCheckRedirect, KindDefaultClient, KindDefaultHelper},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanFile: %v", err)
			}
			if len(findings) != len(tc.wantKinds) {
				t.Fatalf("got %d findings (%v), want %d (%v)", len(findings), findings, len(tc.wantKinds), tc.wantKinds)
			}
			for i, want := range tc.wantKinds {
				if findings[i].Kind != want {
					t.Errorf("finding[%d].Kind = %q, want %q", i, findings[i].Kind, want)
				}
			}
		})
	}
}

func TestPlantedSafeOutboundHTTP(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "http.Client with explicit CheckRedirect",
			src: `package p
import (
	"net/http"
	"time"
)
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
var c = &http.Client{Timeout: 10 * time.Second, CheckRedirect: noRedirect}
`,
		},
		{
			name: "inline func CheckRedirect",
			src: `package p
import "net/http"
var c = http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
`,
		},
		{
			name: "SDK helpers",
			src: `package p
import (
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)
func f(base *http.Client) (*http.Client, *http.Client) {
	return ext.NewSafeHTTPClient(10 * time.Second), ext.CloneNoRedirectClient(base)
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p
import "net/http"
// Never use &http.Client{} or http.DefaultClient or http.Get.
const doc = "&http.Client{} http.DefaultClient http.Get"
var _ = http.MethodGet
`,
		},
		{
			name: "shadowed local variable and struct field named http",
			src: `package p
import "net/http"
type fetcher struct{}
func (fetcher) Get(string) {}
type holder struct{ http fetcher }
func f(http fetcher, h holder) {
	http.Get("https://example.invalid")
	h.http.Get("https://example.invalid")
	_ = http
}
var _ = http.StatusOK
`,
		},
		{
			name: "file without net/http import",
			src: `package p
type httpPkg struct{}
func (httpPkg) Get(string) {}
func f() {
	var http httpPkg
	http.Get("ok")
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestEvaluateBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 2,
		"extensions/b/client.go": 1,
	}

	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: KindMissingCheckRedirect, Detail: "bare"},
		{File: "extensions/a/client.go", Line: 20, Kind: KindDefaultClient, Detail: "default"},
		{File: "extensions/b/client.go", Line: 5, Kind: KindDefaultHelper, Detail: "get"},
	}
	if probs, notices := EvaluateBaseline(exact, baseline); len(probs) != 0 || len(notices) != 0 {
		t.Fatalf("exact baseline match failed: probs=%v notices=%v", probs, notices)
	}

	// Unlisted file with a violation must fail.
	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: KindMissingCheckRedirect, Detail: "bare",
	})
	probs, _ := EvaluateBaseline(unlisted, baseline)
	if len(probs) != 1 || !strings.Contains(probs[0], "extensions/new/client.go") || !strings.Contains(probs[0], "baseline allows 0") {
		t.Fatalf("unlisted file regression not caught: %v", probs)
	}

	// Growth in an already-baselined file must fail.
	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/client.go", Line: 30, Kind: KindDefaultClient, Detail: "default",
	})
	probs, _ = EvaluateBaseline(grown, baseline)
	if len(probs) != 1 || !strings.Contains(probs[0], "extensions/b/client.go") || !strings.Contains(probs[0], "found 2") {
		t.Fatalf("baseline growth not caught: %v", probs)
	}

	// Reduction passes with an actionable notice to tighten the baseline.
	shrunk := exact[:2]
	probs, notices := EvaluateBaseline(shrunk, baseline)
	if len(probs) != 0 {
		t.Fatalf("reduction should not fail: %v", probs)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "extensions/b/client.go") {
		t.Fatalf("expected tightening notice for extensions/b/client.go, got %v", notices)
	}

	// Shrink-only delta check rejects raising an existing entry or adding a new file, and accepts lowering/removing.
	if deltaProbs := EvaluateBaselineDelta(baseline, map[string]int{"extensions/a/client.go": 1}); len(deltaProbs) != 0 {
		t.Fatalf("shrinking baseline rejected: %v", deltaProbs)
	}
	deltaProbs := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go":   3,
		"extensions/b/client.go":   1,
		"extensions/new/client.go": 1,
	})
	if len(deltaProbs) != 2 || !strings.Contains(deltaProbs[0], "extensions/a/client.go") || !strings.Contains(deltaProbs[1], "extensions/new/client.go") {
		t.Fatalf("baseline growth delta not caught: %v", deltaProbs)
	}
}
