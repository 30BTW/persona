package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtensionsInboundServerRatchet scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_SERVERGUARD_BASELINE=1 to
// regenerate the baseline; new files and raised counts are refused.
func TestExtensionsInboundServerRatchet(t *testing.T) {
	parallelExtensionScan(t)
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanServerExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanServerExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_SERVERGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: serverBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(ServerBaselineFilename); err == nil {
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
		if err := os.WriteFile(ServerBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(ServerBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d inbound server/JSON body finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := loadServerBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateServerBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func loadServerBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":tools/httpguard/"+ServerBaselineFilename)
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

func TestPlantedServerGuardViolations(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantKind  FindingKind
		wantSub   string
		wantCount int
	}{
		{
			name: "bare http.ListenAndServe",
			src: `package p
import "net/http"
func f() {
	_ = http.ListenAndServe(":8080", nil)
}
`,
			wantKind:  KindBareListenAndServe,
			wantSub:   "http.ListenAndServe",
			wantCount: 1,
		},
		{
			name: "bare http.ListenAndServeTLS",
			src: `package p
import "net/http"
func f() {
	_ = http.ListenAndServeTLS(":8443", "cert.pem", "key.pem", nil)
}
`,
			wantKind:  KindBareListenAndServe,
			wantSub:   "http.ListenAndServeTLS",
			wantCount: 1,
		},
		{
			name: "aliased http.ListenAndServe",
			src: `package p
import myhttp "net/http"
func f() {
	_ = myhttp.ListenAndServe(":8080", nil)
}
`,
			wantKind:  KindBareListenAndServe,
			wantSub:   "http.ListenAndServe",
			wantCount: 1,
		},
		{
			name: "dot imported ListenAndServe",
			src: `package p
import . "net/http"
func f() {
	_ = ListenAndServe(":8080", nil)
}
`,
			wantKind:  KindBareListenAndServe,
			wantSub:   "http.ListenAndServe",
			wantCount: 1,
		},
		{
			name: "http.Server missing ReadHeaderTimeout",
			src: `package p
import "net/http"
func f(h http.Handler) *http.Server {
	return &http.Server{Addr: "127.0.0.1:8080", Handler: h}
}
`,
			wantKind:  KindMissingReadHeaderTimeout,
			wantSub:   "ReadHeaderTimeout",
			wantCount: 1,
		},
		{
			name: "http.Server with zero ReadHeaderTimeout",
			src: `package p
import "net/http"
func f(h http.Handler) *http.Server {
	return &http.Server{Addr: "127.0.0.1:8080", Handler: h, ReadHeaderTimeout: 0}
}
`,
			wantKind:  KindMissingReadHeaderTimeout,
			wantSub:   "ReadHeaderTimeout",
			wantCount: 1,
		},
		{
			name: "http.Server with zero multiplied duration",
			src: `package p
import (
	"net/http"
	"time"
)
func f(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 0 * time.Second}
}
`,
			wantKind:  KindMissingReadHeaderTimeout,
			wantSub:   "ReadHeaderTimeout",
			wantCount: 1,
		},
		{
			name: "http.Server with negative ReadHeaderTimeout",
			src: `package p
import (
	"net/http"
	"time"
)
func f(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: -time.Second}
}
`,
			wantKind:  KindMissingReadHeaderTimeout,
			wantSub:   "ReadHeaderTimeout",
			wantCount: 1,
		},
		{
			name: "http.Server with time.Duration(0)",
			src: `package p
import (
	"net/http"
	"time"
)
func f(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: time.Duration(0)}
}
`,
			wantKind:  KindMissingReadHeaderTimeout,
			wantSub:   "ReadHeaderTimeout",
			wantCount: 1,
		},
		{
			name: "new(http.Server) without ReadHeaderTimeout",
			src: `package p
import "net/http"
func f() *http.Server {
	return new(http.Server)
}
`,
			wantKind:  KindMissingReadHeaderTimeout,
			wantSub:   "new(http.Server)",
			wantCount: 1,
		},
		{
			name: "unbounded json.NewDecoder on req.Body",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
func f(req *http.Request, dst any) {
	_ = json.NewDecoder(req.Body).Decode(dst)
}
`,
			wantKind:  KindUnboundedJSONDecoder,
			wantSub:   "req.Body",
			wantCount: 1,
		},
		{
			name: "unbounded json.NewDecoder on resp.Body",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
func f(resp *http.Response, dst any) {
	_ = json.NewDecoder(resp.Body).Decode(dst)
}
`,
			wantKind:  KindUnboundedJSONDecoder,
			wantSub:   "resp.Body",
			wantCount: 1,
		},
		{
			name: "unbounded json.NewDecoder on aliased body variable",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
func f(r *http.Request, dst any) {
	raw := r.Body
	_ = json.NewDecoder(raw).Decode(dst)
}
`,
			wantKind:  KindUnboundedJSONDecoder,
			wantSub:   "alias raw of r.Body",
			wantCount: 1,
		},
		{
			name: "unbounded json.NewDecoder via bufio.NewReader(r.Body)",
			src: `package p
import (
	"bufio"
	"encoding/json"
	"net/http"
)
func f(r *http.Request, dst any) {
	_ = json.NewDecoder(bufio.NewReader(r.Body)).Decode(dst)
}
`,
			wantKind:  KindUnboundedJSONDecoder,
			wantSub:   "r.Body",
			wantCount: 1,
		},
		{
			name: "conditionally bounded r.Body inside if without else",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) {
	if maxBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	}
	_ = json.NewDecoder(r.Body).Decode(dst)
}
`,
			wantKind:  KindUnboundedJSONDecoder,
			wantSub:   "r.Body",
			wantCount: 1,
		},
		{
			name: "aliased encoding/json import",
			src: `package p
import (
	myjson "encoding/json"
	"net/http"
)
func f(r *http.Request, dst any) {
	_ = myjson.NewDecoder(r.Body).Decode(dst)
}
`,
			wantKind:  KindUnboundedJSONDecoder,
			wantSub:   "r.Body",
			wantCount: 1,
		},
		{
			name: "http.Server value literal missing ReadHeaderTimeout",
			src: `package p
import "net/http"
func f(h http.Handler) http.Server {
	return http.Server{Addr: "127.0.0.1:8080", Handler: h}
}
`,
			wantKind:  KindMissingReadHeaderTimeout,
			wantSub:   "ReadHeaderTimeout",
			wantCount: 1,
		},
		{
			name: "conditionally aliased r.Body inside if branch",
			src: `package p
import (
	"encoding/json"
	"io"
	"net/http"
)
func f(r *http.Request, dst any, cond bool) {
	var rd io.Reader
	if cond {
		rd = r.Body
	}
	_ = json.NewDecoder(rd).Decode(dst)
}
`,
			wantKind:  KindUnboundedJSONDecoder,
			wantSub:   "alias rd of r.Body",
			wantCount: 1,
		},
		{
			name: "bounded sibling function does not mask unbounded sibling",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
func safe(w http.ResponseWriter, r *http.Request, dst any) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	_ = json.NewDecoder(r.Body).Decode(dst)
}
func bad(r *http.Request, dst any) {
	_ = json.NewDecoder(r.Body).Decode(dst)
}
`,
			wantKind:  KindUnboundedJSONDecoder,
			wantSub:   "r.Body",
			wantCount: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanServerFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanServerFile: %v", err)
			}
			if len(findings) != tc.wantCount {
				t.Fatalf("expected %d finding(s), got %v", tc.wantCount, findings)
			}
			if findings[0].Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", findings[0].Kind, tc.wantKind)
			}
			if !strings.Contains(findings[0].Detail, tc.wantSub) {
				t.Fatalf("detail %q does not contain %q", findings[0].Detail, tc.wantSub)
			}
		})
	}
}

func TestPlantedServerGuardSafe(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "http.Server with ReadHeaderTimeout and srv.ListenAndServe",
			src: `package p
import (
	"net/http"
	"time"
)
func f(h http.Handler) error {
	srv := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return srv.ListenAndServe()
}
`,
		},
		{
			name: "http.Server with identifier ReadHeaderTimeout",
			src: `package p
import (
	"net/http"
	"time"
)
func f(h http.Handler, d time.Duration) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: d}
}
`,
		},
		{
			name: "shadowed local variable named http",
			src: `package p
import "net/http"
type fakeServer struct{}
func (fakeServer) ListenAndServe(string, any) error { return nil }
func f(http fakeServer) error {
	return http.ListenAndServe(":8080", nil)
}
var _ = http.StatusOK
`,
		},
		{
			name: "json.NewDecoder wrapped with http.MaxBytesReader",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request, dst any) {
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(dst)
}
`,
		},
		{
			name: "json.NewDecoder wrapped with io.LimitReader",
			src: `package p
import (
	"encoding/json"
	"io"
	"net/http"
)
func f(resp *http.Response, dst any) {
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(dst)
}
`,
		},
		{
			name: "json.NewDecoder with bounded local variable",
			src: `package p
import (
	"encoding/json"
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request, resp *http.Response, dst any) {
	limited := http.MaxBytesReader(w, r.Body, 64<<10)
	_ = json.NewDecoder(limited).Decode(dst)
	capped := io.LimitReader(resp.Body, 64<<10)
	_ = json.NewDecoder(capped).Decode(dst)
}
`,
		},
		{
			name: "json.NewDecoder after ext.ReadBounded and bytes.NewReader",
			src: `package p
import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/sdk/go/ext"
)
func f(resp *http.Response, dst any) {
	raw, _ := ext.ReadBounded(resp.Body, 64<<10)
	_ = json.NewDecoder(bytes.NewReader(raw)).Decode(dst)
}
`,
		},
		{
			name: "json.NewDecoder after unconditional r.Body = http.MaxBytesReader",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request, dst any) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	_ = json.NewDecoder(r.Body).Decode(dst)
}
`,
		},
		{
			name: "json.NewDecoder after both if/else branches bound r.Body",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request, dst any, large bool) {
	if large {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	}
	_ = json.NewDecoder(r.Body).Decode(dst)
}
`,
		},
		{
			name: "json.NewDecoder on bytes.NewReader and strings.NewReader",
			src: `package p
import (
	"bytes"
	"encoding/json"
	"strings"
)
func f(raw []byte, s string, dst any) {
	_ = json.NewDecoder(bytes.NewReader(raw)).Decode(dst)
	_ = json.NewDecoder(strings.NewReader(s)).Decode(dst)
}
`,
		},
		{
			name: "json.NewDecoder on os.File and bufio.Reader of file",
			src: `package p
import (
	"bufio"
	"encoding/json"
	"os"
)
func f(path string, dst any) {
	file, _ := os.Open(path)
	_ = json.NewDecoder(file).Decode(dst)
	_ = json.NewDecoder(bufio.NewReader(file)).Decode(dst)
}
`,
		},
		{
			name: "test helper package importing testing is exempt",
			src: `package volctest
import (
	"encoding/json"
	"net/http"
	"testing"
)
func Serve(t *testing.T, r *http.Request, dst any) {
	_ = json.NewDecoder(r.Body).Decode(dst)
	_ = http.ListenAndServe(":0", nil)
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p
import (
	"encoding/json"
	"net/http"
)
// http.ListenAndServe(":8080", nil)
// json.NewDecoder(req.Body)
const doc = "http.Server{} json.NewDecoder(r.Body)"
var _ = http.MethodGet
var _ = json.Valid
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanServerFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanServerFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestServerBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/server.go": 1,
		"extensions/b/http.go":   2,
	}

	exact := []Finding{
		{File: "extensions/a/server.go", Line: 10, Kind: KindMissingReadHeaderTimeout, Detail: "http.Server"},
		{File: "extensions/b/http.go", Line: 20, Kind: KindUnboundedJSONDecoder, Detail: "req.Body"},
		{File: "extensions/b/http.go", Line: 30, Kind: KindBareListenAndServe, Detail: "http.ListenAndServe"},
	}
	if problems := EvaluateServerBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	// An unlisted file with a violation must fail with remediation guidance.
	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/main.go", Line: 12, Kind: KindBareListenAndServe, Detail: "http.ListenAndServe",
	})
	problems := EvaluateServerBaseline(unlisted, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/new/main.go") ||
		!strings.Contains(problems[0], "baseline allows 0") ||
		!strings.Contains(problems[0], "ReadHeaderTimeout") ||
		!strings.Contains(problems[0], "MaxBytesReader") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	// Growth in an already-baselined file must fail.
	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/http.go", Line: 40, Kind: KindUnboundedJSONDecoder, Detail: "r.Body",
	})
	problems = EvaluateServerBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/http.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	// A reduction with a stale baseline must fail until the baseline is tightened.
	shrunk := exact[2:]
	problems = EvaluateServerBaseline(shrunk, baseline)
	if len(problems) != 2 {
		t.Fatalf("expected tighten problems for both shrunk files, got %v", problems)
	}
	var sawA, sawB bool
	for _, p := range problems {
		switch {
		case strings.Contains(p, "extensions/a/server.go") && strings.Contains(p, "1 -> 0"):
			sawA = true
		case strings.Contains(p, "extensions/b/http.go") && strings.Contains(p, "2 -> 1"):
			sawB = true
		}
		if !strings.Contains(p, ServerBaselineFilename) || !strings.Contains(p, "UPDATE_SERVERGUARD_BASELINE=1") {
			t.Errorf("tighten message must name the baseline file and update command: %s", p)
		}
	}
	if !sawA || !sawB {
		t.Fatalf("missing shrink guidance: a=%v b=%v in %v", sawA, sawB, problems)
	}

	// The baseline JSON itself may only shrink relative to the base revision.
	if delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/server.go": 1,
		"extensions/b/http.go":   1,
	}); len(delta) != 0 {
		t.Fatalf("shrinking baseline rejected: %v", delta)
	}
	delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/server.go": 2,
		"extensions/new/main.go": 1,
	})
	if len(delta) != 2 {
		t.Fatalf("baseline rise/new entry not caught: %v", delta)
	}
}
