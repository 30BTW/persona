package httpguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func originGuardFindRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "extensions")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "tools", "httpguard")); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate repository root from %q", wd)
		}
		dir = parent
	}
}

func originGuardScanSrc(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := OriginGuardScanFile("extensions/example/x.go", []byte(src), nil)
	if err != nil {
		t.Fatalf("scan failed: %v\nsrc:\n%s", err, src)
	}
	return findings
}

func originGuardRequireKindCount(t *testing.T, findings []Finding, kind OriginGuardKind, want int) {
	t.Helper()
	got := 0
	for _, f := range findings {
		if f.Kind == FindingKind(kind) {
			got++
		}
	}
	if got != want {
		var details []string
		for _, f := range findings {
			details = append(details, f.String())
		}
		t.Fatalf("kind %s: want %d finding(s), got %d:\n%s", kind, want, got, strings.Join(details, "\n"))
	}
}

func originGuardRequireNoFindings(t *testing.T, findings []Finding) {
	t.Helper()
	if len(findings) != 0 {
		var details []string
		for _, f := range findings {
			details = append(details, f.String())
		}
		t.Fatalf("want no findings, got %d:\n%s", len(findings), strings.Join(details, "\n"))
	}
}

func TestOriginGuardBaselineConstants(t *testing.T) {
	if OriginGuardBaselineFilename != "insecure_origin_baseline.json" {
		t.Fatalf("filename = %q", OriginGuardBaselineFilename)
	}
	if want := "tools/httpguard/insecure_origin_baseline.json"; OriginGuardBaselinePath != want {
		t.Fatalf("path = %q, want %q", OriginGuardBaselinePath, want)
	}
	if string(OriginGuardKindGorillaAlwaysAllow) != "originguard_gorilla_checkorigin_always_allow" {
		t.Fatalf("unexpected gorilla kind %q", OriginGuardKindGorillaAlwaysAllow)
	}
}

func TestOriginGuardGorillaCheckOrigin(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "inline always-true callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
}`,
			want: 1,
		},
		{
			name: "named same-package function",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func allowAll(*http.Request) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: allowAll}
}`,
			want: 1,
		},
		{
			name: "local variable callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	allow := func(*http.Request) bool { return true }
	_ = websocket.Upgrader{CheckOrigin: allow}
}`,
			want: 1,
		},
		{
			name: "package variable callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
var allow = func(*http.Request) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	u := websocket.Upgrader{}
	u.CheckOrigin = allow
}`,
			want: 1,
		},
		{
			name: "assignment of inline callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	u := websocket.Upgrader{}
	u.CheckOrigin = func(*http.Request) bool { return true }
}`,
			want: 1,
		},
		{
			name: "aliased import",
			src: `package p
import ("net/http"; ws "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_ = ws.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
}`,
			want: 1,
		},
		{
			name: "dot import",
			src: `package p
import ("net/http"; . "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_ = Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
}`,
			want: 1,
		},
		{
			name: "real same-origin validation",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	u := websocket.Upgrader{}
	u.CheckOrigin = func(r *http.Request) bool {
		return r.Header.Get("Origin") == "https://example.com"
	}
}`,
			want: 0,
		},
		{
			name: "conditional false branch is not always allow",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func allow(r *http.Request) bool {
	if r.Header.Get("Origin") != "https://example.com" {
		return false
	}
	return true
}
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: allow}
}`,
			want: 0,
		},
		{
			name: "local package shadow is not the websocket package",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	websocket := struct{ Upgrader int }{Upgrader: 1}
	_ = websocket
}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, OriginGuardKindGorillaAlwaysAllow, tc.want)
		})
	}
}

func TestOriginGuardWebSocketAcceptOptions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "coder insecure skip verify",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "nhooyr insecure skip verify",
			src: `package p
import ("net/http"; "nhooyr.io/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "aliased coder import",
			src: `package p
import ("net/http"; ws "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = ws.Accept(w, r, &ws.AcceptOptions{InsecureSkipVerify: true})
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "literal false is allowed",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: false})
}`,
			want: 0,
		},
		{
			name: "default options keep verification",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, nil)
}`,
			want: 0,
		},
		{
			name: "wildcard origin pattern",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"*"}})
}`,
			kind: OriginGuardKindWebSocketWildcard, want: 1,
		},
		{
			name: "wildcard among allowlist",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"https://example.com", "*"}})
}`,
			kind: OriginGuardKindWebSocketWildcard, want: 1,
		},
		{
			name: "loopback patterns are allowed",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"http://localhost:*", "127.0.0.1:8080", "[::1]"}})
}`,
			want: 0,
		},
		{
			name: "explicit host pattern is allowed",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"example.com"}})
}`,
			want: 0,
		},
		{
			name: "insecure verify assignment on options variable",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	opts := &websocket.AcceptOptions{}
	opts.InsecureSkipVerify = true
	_, _ = websocket.Accept(w, r, opts)
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "tls config field is not a websocket option",
			src: `package p
import "crypto/tls"
func h() {
	_ = &tls.Config{InsecureSkipVerify: true}
}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

func TestOriginGuardCORS(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "wildcard origin with credentials",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "wildcard credentials through header alias",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Credentials", "true")
	h.Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "static wildcard without credentials is allowed",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			want: 0,
		},
		{
			name: "credentials with fixed allowlist origin is allowed",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Allow-Origin", "https://example.com")
}`,
			want: 0,
		},
		{
			name: "unconditional origin reflection",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "reflection through header alias",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "map index slice write reflection",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header()["Access-Control-Allow-Origin"] = []string{r.Header.Get("Origin")}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "same-origin check with early return",
			src: `package p
import ("net/http"; "net/url"; "strings")
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	u, _ := url.Parse(origin)
	if !strings.EqualFold(u.Host, r.Host) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			want: 0,
		},
		{
			name: "allowlist map guard",
			src: `package p
import "net/http"
var allowed = map[string]bool{"https://example.com": true}
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if !allowed[origin] {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			want: 0,
		},
		{
			name: "slices.Contains allowlist guard",
			src: `package p
import ("net/http"; "slices")
var allowed = []string{"https://example.com"}
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if !slices.Contains(allowed, origin) {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			want: 0,
		},
		{
			name: "loopback prefix exemption",
			src: `package p
import ("net/http"; "strings")
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if strings.HasPrefix(origin, "http://localhost:") {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
}`,
			want: 0,
		},
		{
			name: "named validator function with early return",
			src: `package p
import "net/http"
func isAllowedOrigin(r *http.Request) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	if !isAllowedOrigin(r) {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
}`,
			want: 0,
		},
		{
			name: "named validator on origin variable",
			src: `package p
import "net/http"
func originAllowed(origin string) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if originAllowed(origin) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
}`,
			want: 0,
		},
		{
			name: "validation only in one branch does not cover post-if reflection",
			src: `package p
import "net/http"
var allowed = map[string]bool{}
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if allowed[origin] {
		_ = origin
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "header name resolved from constant case-insensitive",
			src: `package p
import "net/http"
const allowOriginHeader = "ACCESS-CONTROL-ALLOW-ORIGIN"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set(allowOriginHeader, "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "reflection inside handler function literal",
			src: `package p
import "net/http"
func h() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	})
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

// TestExtensionsNoUnsafeOrigin scans the real extensions/ tree and enforces the
// shrink-only baseline. Set UPDATE_ORIGINGUARD_BASELINE=1 to regenerate it; a rise
// or a newly listed file against CI_BASE_SHA is refused.
func TestExtensionsNoUnsafeOrigin(t *testing.T) {
	repoRoot := originGuardFindRepoRoot(t)
	findings, checked, err := OriginGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("OriginGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, OriginGuardBaselinePath)
	var baseline Baseline
	if os.Getenv(originGuardUpdateEnv) == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: originGuardBaselineDescription, Files: actual}
		if prev, ok := originGuardLoadBaselineAtBase(repoRoot, os.Getenv("CI_BASE_SHA")); ok {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
				if _, existed := prev.Files[file]; !existed {
					t.Fatalf("refusing to add a new baseline file %s", file)
				}
			}
			baseline.Description = prev.Description
		}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(filepath.Join("..", "..", OriginGuardBaselinePath))
		if err != nil {
			baseline, err = LoadBaseline(baselinePath)
			if err != nil {
				t.Fatalf("LoadBaseline: %v", err)
			}
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d unsafe origin finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := originGuardLoadBaselineAtBase(repoRoot, os.Getenv("CI_BASE_SHA")); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}
	for _, problem := range OriginGuardEvaluateBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}
