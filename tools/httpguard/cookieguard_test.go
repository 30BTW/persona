package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cookieGuardBaselineDescription is the text written when regenerating the
// baseline with UPDATE_COOKIEGUARD_BASELINE=1.
const cookieGuardBaselineDescription = "Shrink-only baseline of insecure cookie attributes in extensions/ non-test Go code: http.SetCookie cookies missing HttpOnly for credential/session names or explicitly setting HttpOnly:false, missing or default SameSite (and SameSite=None without Secure), and direct Set-Cookie response headers for session/auth cookies missing HttpOnly or SameSite. Pure UI preference/readable-theme cookies and JavaScript-readable CSRF double-submit cookies are exempt from the HttpOnly rule; deletion cookies (MaxAge<0, expired) are ignored. Entries here are retained for avoided directories or open-PR collisions. Counts may stay the same or decrease, never increase; files not listed allow 0."

func cookieGuardFindRepoRoot(t *testing.T) string {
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

func cookieGuardBaselineAbsPath(root string) string {
	return filepath.Join(root, filepath.FromSlash(cookieGuardBaselineRelPath))
}

// cookieGuardLoadBaselineAtBase reads the baseline at a base commit. BASE_SHA is
// honored first (the ratchet reference), then CI_BASE_SHA / BASE_REF, then the
// local upstream/main and origin/main refs. A missing file means the introducing
// PR.
func cookieGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (CookieGuardBaseline, bool) {
	t.Helper()
	var refs []string
	if sha := strings.TrimSpace(os.Getenv(cookieGuardBaseSHAEnv)); sha != "" {
		refs = append(refs, sha)
	}
	if sha := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); sha != "" {
		refs = append(refs, sha)
	}
	if ref := strings.TrimSpace(os.Getenv("BASE_REF")); ref != "" {
		refs = append(refs, ref)
	}
	refs = append(refs, "upstream/main", "origin/main")
	for _, ref := range refs {
		out, err := exec.Command("git", "-C", repoRoot, "show", ref+":"+cookieGuardBaselineRelPath).Output()
		if err != nil {
			continue
		}
		var b CookieGuardBaseline
		if err := json.Unmarshal(out, &b); err != nil {
			t.Fatalf("parse base baseline at %s: %v", ref, err)
		}
		if b.Files == nil {
			b.Files = map[string]int{}
		}
		return b, true
	}
	return CookieGuardBaseline{}, false
}

// TestCookieGuardExtensionsBaseline scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_COOKIEGUARD_BASELINE=1 to regenerate it;
// regeneration never adds a key or raises an existing count.
func TestCookieGuardExtensionsBaseline(t *testing.T) {
	repoRoot := cookieGuardFindRepoRoot(t)
	findings, checked, err := CookieGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("CookieGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := cookieGuardBaselineAbsPath(repoRoot)

	if os.Getenv(cookieGuardUpdateEnv) == "1" {
		actual := CookieGuardCountByFile(findings)
		if prev, err := CookieGuardLoadBaseline(baselinePath); err == nil {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
		}
		if prev, ok := cookieGuardLoadBaselineAtBase(t, repoRoot); ok {
			for _, problem := range CookieGuardBaselineDelta(prev.Files, actual) {
				t.Fatalf("refusing to raise baseline vs base: %s", problem)
			}
		}
		baseline := CookieGuardBaseline{Description: cookieGuardBaselineDescription, Files: actual}
		var buf strings.Builder
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(baseline); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, []byte(buf.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s with %d finding(s) across %d file(s)", cookieGuardBaselineFilename, len(findings), len(actual))
		return
	}

	baseline, err := CookieGuardLoadBaseline(baselinePath)
	if err != nil {
		t.Fatalf("CookieGuardLoadBaseline: %v", err)
	}
	t.Logf("checked %d non-test Go files under extensions/: %d cookie finding(s) across %d file(s)",
		checked, len(findings), len(CookieGuardCountByFile(findings)))

	if prev, ok := cookieGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range CookieGuardBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := CookieGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Log(notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func cookieGuardScanSrc(t *testing.T, src string) []CookieGuardFinding {
	t.Helper()
	findings, err := CookieGuardScanFile("extensions/x/x.go", []byte(src))
	if err != nil {
		t.Fatalf("scan source: %v\nsource:\n%s", err, src)
	}
	return findings
}

func cookieGuardKindCounts(findings []CookieGuardFinding) map[CookieGuardKind]int {
	out := map[CookieGuardKind]int{}
	for _, f := range findings {
		out[f.Kind]++
	}
	return out
}

func cookieGuardAssertCounts(t *testing.T, name, src string, want map[CookieGuardKind]int) {
	t.Helper()
	findings := cookieGuardScanSrc(t, src)
	got := cookieGuardKindCounts(findings)
	if len(got) != len(want) {
		t.Fatalf("%s: got %v want %v; findings: %+v", name, got, want, findings)
	}
	for kind, n := range want {
		if got[kind] != n {
			t.Fatalf("%s: kind %q got %d want %d (all=%v)", name, kind, got[kind], n, findings)
		}
	}
}

func cookieGuardHandler(body string) string {
	return "package ext\n\nimport \"net/http\"\n\nfunc h(w http.ResponseWriter, r *http.Request) {\n" + body + "\n}\n"
}

func TestCookieGuardHttpOnlyLiteral(t *testing.T) {
	cookieGuardAssertCounts(t, "session missing both", cookieGuardHandler(`
c := &http.Cookie{Name: "session", Value: "v"}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "explicit true and lax safe", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "explicit false flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: false, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	cookieGuardAssertCounts(t, "explicit false on arbitrary name flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "track", HttpOnly: false, SameSite: http.SameSiteStrictMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})
}

func TestCookieGuardHttpOnlySensitiveNames(t *testing.T) {
	names := []string{
		"session", "sessionid", "session_id", "sid", "auth", "auth_token",
		"access_token", "refresh_token", "token", "jwt", "oauth", "oauth_state",
		"state", "nonce", "login", "refresh", "credential", "password", "secret",
	}
	for _, name := range names {
		src := cookieGuardHandler(`
c := &http.Cookie{Name: ` + "`" + name + "`" + `, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`)
		findings := cookieGuardScanSrc(t, src)
		if cookieGuardKindCounts(findings)[CookieGuardMissingHttpOnly] != 1 {
			t.Errorf("name %q: expected missing_httponly, got %+v", name, findings)
		}
	}
}

func TestCookieGuardHttpOnlyExemptions(t *testing.T) {
	// Pure UI preference / readable theme cookies are exempt from HttpOnly.
	for _, name := range []string{"theme", "ui-theme", "locale", "language", "user_pref", "sidebar_collapsed", "color_scheme"} {
		src := cookieGuardHandler(`
c := &http.Cookie{Name: ` + "`" + name + "`" + `, HttpOnly: false, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`)
		if findings := cookieGuardScanSrc(t, src); len(findings) != 0 {
			t.Errorf("UI name %q: expected no findings, got %+v", name, findings)
		}
	}

	// JavaScript-readable CSRF double-submit cookies are exempt from HttpOnly.
	for _, name := range []string{"csrf_token", "csrf-token", "XSRF-TOKEN", "_csrf", "xsrf"} {
		src := cookieGuardHandler(`
c := &http.Cookie{Name: ` + "`" + name + "`" + `, HttpOnly: false, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`)
		if findings := cookieGuardScanSrc(t, src); len(findings) != 0 {
			t.Errorf("CSRF name %q: expected no findings, got %+v", name, findings)
		}
	}

	// Exemption does not swallow the general SameSite rule.
	src := cookieGuardHandler(`
c := &http.Cookie{Name: "csrf_token", HttpOnly: false}
http.SetCookie(w, c)`)
	cookieGuardAssertCounts(t, "csrf still needs SameSite", src, map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})
}

func TestCookieGuardHttpOnlyFlowAndBranches(t *testing.T) {
	cookieGuardAssertCounts(t, "assignment true clears", cookieGuardHandler(`
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
c.HttpOnly = true
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "assignment false flags", cookieGuardHandler(`
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
c.HttpOnly = false
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	cookieGuardAssertCounts(t, "local const true resolves", cookieGuardHandler(`
const httpOnly = true
c := &http.Cookie{Name: "session", HttpOnly: httpOnly, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "dynamic bool not treated as safe", cookieGuardHandler(`
var on bool
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
c.HttpOnly = on
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	// Setting HttpOnly only inside one branch does not provably protect all paths.
	cookieGuardAssertCounts(t, "one-sided branch still flags", cookieGuardHandler(`
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
if cond {
	c.HttpOnly = true
}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	// When both if/else branches set true, all paths are covered.
	cookieGuardAssertCounts(t, "both branches true clears", cookieGuardHandler(`
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
if cond {
	c.HttpOnly = true
} else {
	c.HttpOnly = true
}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})
}

func TestCookieGuardSameSite(t *testing.T) {
	cookieGuardAssertCounts(t, "omitted on UI cookie", cookieGuardHandler(`
c := &http.Cookie{Name: "theme", HttpOnly: true}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "default mode flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteDefaultMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	for _, mode := range []string{"SameSiteLaxMode", "SameSiteStrictMode"} {
		cookieGuardAssertCounts(t, mode+" safe", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.`+mode+`}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})
	}

	cookieGuardAssertCounts(t, "none without secure flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteNoneMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "none with secure safe", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "none with explicit false secure flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, Secure: false, SameSite: http.SameSiteNoneMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "assignment lax clears", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true}
c.SameSite = http.SameSiteStrictMode
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "dynamic sameSite flagged", cookieGuardHandler(`
var mode http.SameSite
c := &http.Cookie{Name: "session", HttpOnly: true}
c.SameSite = mode
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "const none plus const secure resolves", cookieGuardHandler(`
const ss = http.SameSiteNoneMode
const sec = true
c := &http.Cookie{Name: "session", HttpOnly: true, Secure: sec, SameSite: ss}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})
}

func TestCookieGuardCookieConstructorsAndAliases(t *testing.T) {
	cookieGuardAssertCounts(t, "var value literal", cookieGuardHandler(`
var c http.Cookie = http.Cookie{Name: "session"}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "var zero cookie then fields", cookieGuardHandler(`
var c http.Cookie
c.Name = "session"
c.HttpOnly = true
c.SameSite = http.SameSiteLaxMode
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "new cookie unnamed still enforces SameSite", cookieGuardHandler(`
http.SetCookie(w, new(http.Cookie))`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "new cookie named and protected", cookieGuardHandler(`
c := new(http.Cookie)
c.Name = "session"
c.HttpOnly = true
c.SameSite = http.SameSiteLaxMode
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "inline composite pointer", cookieGuardHandler(`
http.SetCookie(w, &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode})`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "alias tracks fields", cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
d := c
d.HttpOnly = true
d.SameSite = http.SameSiteLaxMode
http.SetCookie(w, d)`), map[CookieGuardKind]int{})
}

func TestCookieGuardDeletionCookiesExempt(t *testing.T) {
	cookieGuardAssertCounts(t, "negative maxage literal", cookieGuardHandler(`
c := &http.Cookie{Name: "session", MaxAge: -1}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "negative maxage assignment", cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
c.MaxAge = -1
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	srcTime := `package ext

import (
	"net/http"
	"time"
)

func h(w http.ResponseWriter) {
	c := &http.Cookie{Name: "session", Expires: time.Time{}}
	http.SetCookie(w, c)
}
`
	cookieGuardAssertCounts(t, "zero expires", srcTime, map[CookieGuardKind]int{})
}

func TestCookieGuardImportAliasesAndShadowing(t *testing.T) {
	// Real net/http aliased under a custom name is still recognized.
	src := `package ext

import h "net/http"

func hh(w h.ResponseWriter) {
	c := &h.Cookie{Name: "session"}
	h.SetCookie(w, c)
}
`
	cookieGuardAssertCounts(t, "custom import alias", src, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	// Dot import is recognized.
	srcDot := `package ext

import . "net/http"

func hd(w ResponseWriter) {
	SetCookie(w, &Cookie{Name: "session"})
}
`
	cookieGuardAssertCounts(t, "dot import", srcDot, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	// A different package imported as http is not net/http.
	srcOther := `package ext

import http "example.com/notnethttp"

func f() {
	http.SetCookie(nil, &http.Cookie{Name: "session"})
}
`
	cookieGuardAssertCounts(t, "non-net/http import path", srcOther, map[CookieGuardKind]int{})

	// A local variable shadowing the http package name is not the net/http API.
	srcShadow := `package ext

import "net/http"

func g(w http.ResponseWriter) {
	http := struct{ SetCookie func(interface{}, interface{}) }{}
	http.SetCookie(w, &http.Cookie{Name: "session"})
}
`
	cookieGuardAssertCounts(t, "local shadow", srcShadow, map[CookieGuardKind]int{})
}

func TestCookieGuardHeaderWrite(t *testing.T) {
	cookieGuardAssertCounts(t, "complete static header safe", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; Path=/; HttpOnly; SameSite=Lax")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "missing flags header", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; Path=/")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "missing samesite header", cookieGuardHandler(`
w.Header().Add("Set-Cookie", "session=abc; Path=/; HttpOnly")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "none without secure header", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=None")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "none with secure header safe", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; HttpOnly; Secure; SameSite=None")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "concatenated header skeleton", cookieGuardHandler(`
tok := "x"
w.Header().Set("Set-Cookie", "session=" + tok + "; Path=/; HttpOnly")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "ui cookie header not in scope", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "theme=dark")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "csrf header not in scope", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "csrf_token=abc")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "delete header max-age zero exempt", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=; Max-Age=0; HttpOnly; SameSite=Lax")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "delete header negative max-age exempt", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=; Max-Age=-1")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "delete header past expires exempt", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=; Expires=Thu, 01 Jan 1970 00:00:00 GMT")`), map[CookieGuardKind]int{})
}

func TestCookieGuardHeaderRequestExcluded(t *testing.T) {
	// The request Cookie header must never be treated as a response Set-Cookie.
	cookieGuardAssertCounts(t, "request Cookie header key mismatch", cookieGuardHandler(`
r.Header().Set("Cookie", "session=abc")`), map[CookieGuardKind]int{})

	// Even a Set-Cookie-looking value on a *http.Request receiver is excluded.
	cookieGuardAssertCounts(t, "typed request receiver excluded", cookieGuardHandler(`
r.Header().Set("Set-Cookie", "session=abc")`), map[CookieGuardKind]int{})
}

func TestCookieGuardHeaderCookieString(t *testing.T) {
	cookieGuardAssertCounts(t, "cookie String header mirrors state", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true}
w.Header().Set("Set-Cookie", c.String())`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "cookie String complete safe", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
w.Header().Set("Set-Cookie", c.String())`), map[CookieGuardKind]int{})
}

func TestCookieGuardBaselineDelta(t *testing.T) {
	prev := map[string]int{"extensions/a.go": 2, "extensions/b.go": 1}
	next := map[string]int{"extensions/a.go": 1, "extensions/b.go": 1}
	if problems := CookieGuardBaselineDelta(prev, next); len(problems) != 0 {
		t.Fatalf("decrease/equal should pass, got %v", problems)
	}

	if problems := CookieGuardBaselineDelta(prev, map[string]int{"extensions/a.go": 3}); len(problems) != 1 {
		t.Fatalf("rise should produce one problem, got %v", problems)
	}

	if problems := CookieGuardBaselineDelta(prev, map[string]int{"extensions/new.go": 1}); len(problems) != 1 {
		t.Fatalf("new key should be refused, got %v", problems)
	}
}

func TestCookieGuardBaselineLoadBaseSHA(t *testing.T) {
	dir := t.TempDir()
	rel := cookieGuardBaselineRelPath
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	base := CookieGuardBaseline{Description: "base", Files: map[string]int{"extensions/a.go": 1}}
	raw, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	sha := runGit("rev-parse", "HEAD")

	t.Setenv(cookieGuardBaseSHAEnv, sha)
	got, ok := cookieGuardLoadBaselineAtBase(t, dir)
	if !ok {
		t.Fatal("expected BASE_SHA baseline to be loaded")
	}
	if got.Files["extensions/a.go"] != 1 {
		t.Fatalf("unexpected baseline: %+v", got.Files)
	}

	// A commit without the file reports no baseline rather than failing.
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-q", "-m", "remove")
	second := runGit("rev-parse", "HEAD")
	t.Setenv(cookieGuardBaseSHAEnv, second)
	if _, ok := cookieGuardLoadBaselineAtBase(t, dir); ok {
		t.Fatal("expected missing baseline at commit without file")
	}
}
