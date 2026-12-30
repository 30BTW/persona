package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtensionsUnboundedReadAllRatchet scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_BODYGUARD_BASELINE=1 to
// regenerate the baseline; new files and raised counts are refused.
func TestExtensionsUnboundedReadAllRatchet(t *testing.T) {
	parallelExtensionScan(t)
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanBodyExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanBodyExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_BODYGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: bodyBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(BodyBaselineFilename); err == nil {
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
		if err := os.WriteFile(BodyBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(BodyBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d unbounded body read(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := loadBodyBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateBodyBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func loadBodyBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":tools/httpguard/"+BodyBaselineFilename)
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

func TestPlantedUnboundedBodyRead(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "bare response body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(resp *http.Response) {
	_, _ = io.ReadAll(resp.Body)
}
`,
			want: "resp.Body",
		},
		{
			name: "bare request body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(r *http.Request) {
	_, _ = io.ReadAll(r.Body)
}
`,
			want: "r.Body",
		},
		{
			name: "local alias of response body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(resp *http.Response) {
	b := resp.Body
	_, _ = io.ReadAll(b)
}
`,
			want: "alias b of resp.Body",
		},
		{
			name: "ioutil.ReadAll response body",
			src: `package p
import (
	"io/ioutil"
	"net/http"
)
func f(resp *http.Response) {
	_, _ = ioutil.ReadAll(resp.Body)
}
`,
			want: "resp.Body",
		},
		{
			name: "aliased io import",
			src: `package p
import (
	i "io"
	"net/http"
)
func f(resp *http.Response) {
	_, _ = i.ReadAll(resp.Body)
}
`,
			want: "resp.Body",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanBodyFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanBodyFile: %v", err)
			}
			if len(findings) != 1 {
				t.Fatalf("expected 1 finding, got %v", findings)
			}
			if findings[0].Kind != KindUnboundedBodyRead {
				t.Fatalf("kind = %q, want %q", findings[0].Kind, KindUnboundedBodyRead)
			}
			if !strings.Contains(findings[0].Detail, tc.want) {
				t.Fatalf("detail %q does not contain %q", findings[0].Detail, tc.want)
			}
		})
	}
}

func TestPlantedBoundedBodyRead(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "io.LimitReader wrapper",
			src: `package p
import (
	"io"
	"net/http"
)
func f(resp *http.Response) {
	_, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}
`,
		},
		{
			name: "ext.ReadBounded wrapper",
			src: `package p
import (
	"io"
	"net/http"

	"github.com/nwverse/persona/sdk/go/ext"
)
func f(resp *http.Response) {
	_, _ = ext.ReadBounded(resp.Body, 1<<20)
}
`,
		},
		{
			name: "MaxBytesReader reassigned to request body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	_, _ = io.ReadAll(r.Body)
}
`,
		},
		{
			name: "alias of LimitReader",
			src: `package p
import (
	"io"
	"net/http"
)
func f(resp *http.Response) {
	b := io.LimitReader(resp.Body, 1<<20)
	_, _ = io.ReadAll(b)
}
`,
		},
		{
			name: "body field replaced by bytes.Reader",
			src: `package p
import (
	"bytes"
	"io"
	"net/http"
)
func f(r *http.Request) {
	r.Body = bytes.NewReader([]byte("hello"))
	_, _ = io.ReadAll(r.Body)
}
`,
		},
		{
			name: "bytes.NewReader directly",
			src: `package p
import (
	"bytes"
	"io"
)
func f() {
	_, _ = io.ReadAll(bytes.NewReader([]byte("hello")))
}
`,
		},
		{
			name: "os.Open file",
			src: `package p
import (
	"io"
	"os"
)
func f(path string) {
	file, _ := os.Open(path)
	_, _ = io.ReadAll(file)
}
`,
		},
		{
			name: "gzip reader of memory bytes",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(raw []byte) {
	r, _ := gzip.NewReader(bytes.NewReader(raw))
	_, _ = io.ReadAll(r)
}
`,
		},
		{
			name: "non Body selector",
			src: `package p
import (
	"io"
)
type page struct{ Content io.Reader }
func f(p page) {
	_, _ = io.ReadAll(p.Content)
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p
// io.ReadAll(resp.Body) is forbidden without a bound.
const doc = "io.ReadAll(resp.Body)"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanBodyFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanBodyFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestBodyBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   2,
	}

	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: KindUnboundedBodyRead, Detail: "resp.Body"},
		{File: "extensions/b/site.go", Line: 20, Kind: KindUnboundedBodyRead, Detail: "res.Body"},
		{File: "extensions/b/site.go", Line: 30, Kind: KindUnboundedBodyRead, Detail: "r.Body"},
	}
	if problems := EvaluateBodyBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	// An unlisted file with a violation must fail and point at the fixes.
	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: KindUnboundedBodyRead, Detail: "resp.Body",
	})
	problems := EvaluateBodyBaseline(unlisted, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/new/client.go") ||
		!strings.Contains(problems[0], "baseline allows 0") ||
		!strings.Contains(problems[0], "ext.ReadBounded") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	// Growth in an already-baselined file must fail.
	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/site.go", Line: 40, Kind: KindUnboundedBodyRead, Detail: "req.Body",
	})
	problems = EvaluateBodyBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/site.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	// A reduction with a stale baseline must fail until the baseline is tightened.
	shrunk := exact[2:] // only one of the two b findings remains
	problems = EvaluateBodyBaseline(shrunk, baseline)
	if len(problems) != 2 {
		t.Fatalf("expected tighten problems for both shrunk files, got %v", problems)
	}
	var sawA, sawB bool
	for _, p := range problems {
		switch {
		case strings.Contains(p, "extensions/a/client.go") && strings.Contains(p, "1 -> 0"):
			sawA = true
		case strings.Contains(p, "extensions/b/site.go") && strings.Contains(p, "2 -> 1"):
			sawB = true
		}
		if !strings.Contains(p, "unbounded_readall_baseline.json") {
			t.Errorf("tighten message must name the baseline file: %s", p)
		}
	}
	if !sawA || !sawB {
		t.Fatalf("missing shrink guidance: a=%v b=%v in %v", sawA, sawB, problems)
	}

	// The baseline JSON itself may only shrink relative to the base revision.
	if delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   1,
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
