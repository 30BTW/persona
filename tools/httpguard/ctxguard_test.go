package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtensionsNoContextRequestRatchet scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_CTXGUARD_BASELINE=1 to
// regenerate the baseline; new files and raised counts are refused.
func TestExtensionsNoContextRequestRatchet(t *testing.T) {
	parallelExtensionScan(t)
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanCtxExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanCtxExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_CTXGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: ctxBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(CtxBaselineFilename); err == nil {
			// Shrink-only update: refuse to add unlisted files or raise counts.
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
			baseline.Description = prev.Description
		}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(CtxBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(CtxBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d http.NewRequest call(s) without context across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := loadCtxBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateCtxBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func loadCtxBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":tools/httpguard/"+CtxBaselineFilename)
	out, err := cmd.Output()
	if err != nil {
		// Baseline did not exist at baseRef (the PR introducing the ratchet).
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

func TestPlantedNoContextRequest(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
	}{
		{
			name: "bare http.NewRequest",
			src: `package p
import "net/http"
func f() {
	_, _ = http.NewRequest(http.MethodGet, "https://example.invalid", nil)
}
`,
			wantCount: 1,
		},
		{
			name: "aliased net/http import",
			src: `package p
import myhttp "net/http"
func f() {
	_, _ = myhttp.NewRequest(myhttp.MethodPost, "https://example.invalid", nil)
}
`,
			wantCount: 1,
		},
		{
			name: "dot net/http import",
			src: `package p
import . "net/http"
func f() {
	_, _ = NewRequest(MethodGet, "https://example.invalid", nil)
}
`,
			wantCount: 1,
		},
		{
			name: "multiple calls in branches",
			src: `package p
import (
	"io"
	"net/http"
)
func f(body io.Reader) {
	if body != nil {
		_, _ = http.NewRequest(http.MethodPost, "https://example.invalid", body)
	} else {
		_, _ = http.NewRequest(http.MethodPost, "https://example.invalid", nil)
	}
}
`,
			wantCount: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanCtxFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanCtxFile: %v", err)
			}
			if len(findings) != tc.wantCount {
				t.Fatalf("expected %d finding(s), got %v", tc.wantCount, findings)
			}
			for i, f := range findings {
				if f.Kind != KindNoContextRequest {
					t.Errorf("finding[%d].Kind = %q, want %q", i, f.Kind, KindNoContextRequest)
				}
				if !strings.Contains(f.Detail, "http.NewRequestWithContext") {
					t.Errorf("finding[%d].Detail %q does not mention http.NewRequestWithContext", i, f.Detail)
				}
			}
		})
	}
}

func TestPlantedContextSafeRequest(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "http.NewRequestWithContext default import",
			src: `package p
import (
	"context"
	"net/http"
)
func f(ctx context.Context) {
	_, _ = http.NewRequestWithContext(ctx, http.MethodGet, "https://example.invalid", nil)
}
`,
		},
		{
			name: "http.NewRequestWithContext aliased import",
			src: `package p
import (
	"context"
	myhttp "net/http"
)
func f(ctx context.Context) {
	_, _ = myhttp.NewRequestWithContext(ctx, myhttp.MethodGet, "https://example.invalid", nil)
}
`,
		},
		{
			name: "http.NewRequestWithContext dot import",
			src: `package p
import (
	"context"
	. "net/http"
)
func f(ctx context.Context) {
	_, _ = NewRequestWithContext(ctx, MethodGet, "https://example.invalid", nil)
}
`,
		},
		{
			name: "custom package NewRequest without net/http",
			src: `package p
type customPkg struct{}
func (customPkg) NewRequest(string) {}
func f(c customPkg) {
	c.NewRequest("https://example.invalid")
}
`,
		},
		{
			name: "custom package NewRequest alongside net/http",
			src: `package p
import "net/http"
type rpcBuilder struct{}
func (rpcBuilder) NewRequest(string) {}
func f(rpc rpcBuilder) {
	rpc.NewRequest("ping")
}
var _ = http.StatusOK
`,
		},
		{
			name: "shadowed local variable and struct field named http",
			src: `package p
import "net/http"
type builder struct{}
func (builder) NewRequest(string) {}
type holder struct{ http builder }
func f(http builder, h holder) {
	http.NewRequest("https://example.invalid")
	h.http.NewRequest("https://example.invalid")
}
var _ = http.StatusOK
`,
		},
		{
			name: "shadowed local NewRequest with dot import",
			src: `package p
import . "net/http"
func NewRequest(string) {}
func f() {
	NewRequest("local")
}
var _ = StatusOK
`,
		},
		{
			name: "comments and strings only",
			src: `package p
import "net/http"
// Never call http.NewRequest(http.MethodGet, url, nil).
const doc = "http.NewRequest(http.MethodGet, url, nil)"
var _ = http.MethodGet
`,
		},
		{
			name: "blank net/http import",
			src: `package p
import _ "net/http"
type httpPkg struct{}
func (httpPkg) NewRequest(string) {}
func f(http httpPkg) {
	http.NewRequest("ok")
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanCtxFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanCtxFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestCtxBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/client.go": 2,
	}

	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: KindNoContextRequest, Detail: "http.NewRequest"},
		{File: "extensions/b/client.go", Line: 20, Kind: KindNoContextRequest, Detail: "http.NewRequest"},
		{File: "extensions/b/client.go", Line: 30, Kind: KindNoContextRequest, Detail: "http.NewRequest"},
	}
	if problems := EvaluateCtxBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	// An unlisted file with a violation must fail and guide to http.NewRequestWithContext.
	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: KindNoContextRequest, Detail: "http.NewRequest",
	})
	problems := EvaluateCtxBaseline(unlisted, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/new/client.go") ||
		!strings.Contains(problems[0], "baseline allows 0") ||
		!strings.Contains(problems[0], "http.NewRequestWithContext") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	// Growth in an already-baselined file must fail.
	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/client.go", Line: 40, Kind: KindNoContextRequest, Detail: "http.NewRequest",
	})
	problems = EvaluateCtxBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/client.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	// A reduction with a stale baseline must fail until the baseline is tightened.
	shrunk := exact[2:] // only one of the two b findings remains
	problems = EvaluateCtxBaseline(shrunk, baseline)
	if len(problems) != 2 {
		t.Fatalf("expected tighten problems for both shrunk files, got %v", problems)
	}
	var sawA, sawB bool
	for _, p := range problems {
		switch {
		case strings.Contains(p, "extensions/a/client.go") && strings.Contains(p, "1 -> 0"):
			sawA = true
		case strings.Contains(p, "extensions/b/client.go") && strings.Contains(p, "2 -> 1"):
			sawB = true
		}
		if !strings.Contains(p, CtxBaselineFilename) || !strings.Contains(p, "UPDATE_CTXGUARD_BASELINE=1") {
			t.Errorf("tighten message must name the baseline file and update command: %s", p)
		}
	}
	if !sawA || !sawB {
		t.Fatalf("missing shrink guidance: a=%v b=%v in %v", sawA, sawB, problems)
	}

	// The baseline JSON itself may only shrink relative to the base revision.
	if delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/client.go": 1,
	}); len(delta) != 0 {
		t.Fatalf("shrinking baseline rejected: %v", delta)
	}
	delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go":   2,
		"extensions/new/client.go": 1,
	})
	if len(delta) != 2 {
		t.Fatalf("baseline rise/new entry not caught: %v", delta)
	}
}
