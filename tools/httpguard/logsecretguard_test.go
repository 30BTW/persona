package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// logSecretGuardTestRoot locates the repository root from the package working
// directory, mirroring the production lookup and staying correct under
// -trimpath.
func logSecretGuardTestRoot(t *testing.T) string {
	t.Helper()
	return logSecretGuardFindRepoRoot(t)
}

// TestExtensionsNoNewLogSecretLeak scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_LOGSECRETGUARD_BASELINE=1 to
// regenerate tools/httpguard/log_secret_baseline.json; regeneration never
// raises an existing count.
func TestExtensionsNoNewLogSecretLeak(t *testing.T) {
	repoRoot := logSecretGuardTestRoot(t)
	findings, checked, err := logSecretGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("logSecretGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, logSecretGuardBaselinePath)

	var baseline Baseline
	if os.Getenv("UPDATE_LOGSECRETGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)

		// Refuse to raise counts above the baseline currently on disk.
		if prev, err := LoadBaseline(baselinePath); err == nil {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
		}

		// Also refuse to raise relative to the base branch baseline.
		if prev, ok := logSecretGuardLoadBaselineAtBase(t, repoRoot); ok {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d) vs base", file, prev.Files[file], got)
				}
			}
		}

		baseline = Baseline{Description: logSecretGuardBaselineDescription, Files: actual}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s with %d finding(s) across %d file(s)", logSecretGuardBaselineFilename, len(findings), len(actual))
		return
	}

	baseline, err = LoadBaseline(baselinePath)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}

	t.Logf("checked %d non-test Go files under extensions/: %d credential sink finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := logSecretGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := logSecretGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Log(notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

// logSecretGuardLoadBaselineAtBase reads the baseline at a base ref. CI_BASE_SHA
// and BASE_REF take precedence; upstream/main and origin/main are local
// fallbacks. A missing file means this is the introducing PR.
func logSecretGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	var refs []string
	if sha := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); sha != "" {
		refs = append(refs, sha)
	}
	if ref := strings.TrimSpace(os.Getenv("BASE_REF")); ref != "" {
		refs = append(refs, ref)
	}
	refs = append(refs, "upstream/main", "origin/main")
	for _, ref := range refs {
		out, err := exec.Command("git", "-C", repoRoot, "show", ref+":"+logSecretGuardBaselinePath).Output()
		if err != nil {
			continue
		}
		var b Baseline
		if err := json.Unmarshal(out, &b); err != nil {
			t.Fatalf("parse base baseline at %s: %v", ref, err)
		}
		if b.Files == nil {
			b.Files = map[string]int{}
		}
		return b, true
	}
	return Baseline{}, false
}

func logSecretGuardScanSrc(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := LogSecretGuardScanFile("extensions/p/x.go", []byte(src))
	if err != nil {
		t.Fatalf("LogSecretGuardScanFile: %v\nsrc:\n%s", err, src)
	}
	return findings
}

func logSecretGuardFindingLines(findings []Finding) []int {
	lines := make([]int, 0, len(findings))
	for _, f := range findings {
		lines = append(lines, f.Line)
	}
	return lines
}

func TestLogSecretGuardDetectsLogSinks(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want int
	}{
		{"log.Printf token param", "package x\nimport \"log\"\nfunc f(token string) { log.Printf(\"%s\", token) }", 1},
		{"log.Print accessToken", "package x\nimport \"log\"\nfunc f(accessToken string) { log.Print(accessToken) }", 1},
		{"log.Println password", "package x\nimport \"log\"\nfunc f(password string) { log.Println(password) }", 1},
		{"log.Fatalf apiKey", "package x\nimport \"log\"\nfunc f(apiKey string) { log.Fatalf(\"%s\", apiKey) }", 1},
		{"log.Panicln refreshToken", "package x\nimport \"log\"\nfunc f(refreshToken string) { log.Panicln(refreshToken) }", 1},
		{"aliased stdlog", "package x\nimport stdlog \"log\"\nfunc f(token string) { stdlog.Print(token) }", 1},
		{"fmt.Printf token", "package x\nimport \"fmt\"\nfunc f(token string) { fmt.Printf(\"%s\", token) }", 1},
		{"fmt.Fprintf stderr", "package x\nimport (\n \"fmt\"\n \"os\"\n)\nfunc f(token string) { fmt.Fprintf(os.Stderr, \"%s\", token) }", 1},
		{"fmt.Fprintln stdout", "package x\nimport (\n \"fmt\"\n \"os\"\n)\nfunc f(token string) { fmt.Fprintln(os.Stdout, token) }", 1},
		{"fmt.Fprintf stdout alias", "package x\nimport (\n \"fmt\"\n \"os\"\n)\nfunc f(token string) { out := os.Stdout; fmt.Fprintf(out, \"%s\", token) }", 1},
		{"slog kv value tok", "package x\nimport \"log/slog\"\nfunc f(tok string) { slog.Info(\"msg\", \"token\", tok) }", 1},
		{"slog kv clientSecret", "package x\nimport \"log/slog\"\nfunc f(clientSecret string) { slog.Warn(\"msg\", \"secret\", clientSecret) }", 1},
		{"slog ErrorContext", "package x\nimport (\n \"context\"\n \"log/slog\"\n)\nfunc f(token string) { slog.ErrorContext(context.Background(), \"msg\", \"token\", token) }", 1},
		{"slog Log level", "package x\nimport (\n \"context\"\n \"log/slog\"\n)\nfunc f(token string) { slog.Log(context.Background(), slog.LevelInfo, \"msg\", \"token\", token) }", 1},
		{"slog Attr", "package x\nimport \"log/slog\"\nfunc f(tok string) { slog.Info(\"msg\", slog.String(\"token\", tok)) }", 1},
		{"logger method default", "package x\nimport \"log/slog\"\nfunc f(token string) { logger := slog.Default(); logger.Error(\"msg\", \"token\", token) }", 1},
		{"typed slog logger", "package x\nimport \"log/slog\"\nfunc f(l *slog.Logger, token string) { l.Warn(\"msg\", \"token\", token) }", 1},
		{"env getenv taint", "package x\nimport (\n \"log\"\n \"os\"\n)\nfunc f() { token := os.Getenv(\"SOME_API_TOKEN\"); log.Print(token) }", 1},
		{"env lookupenv taint", "package x\nimport (\n \"log\"\n \"os\"\n)\nfunc f() { token, _ := os.LookupEnv(\"CLIENT_SECRET\"); log.Print(token) }", 1},
		{"header get taint", "package x\nimport (\n \"log\"\n \"net/http\"\n)\nfunc f(r *http.Request) { token := r.Header.Get(\"Authorization\"); log.Print(token) }", 1},
		{"header get in slog", "package x\nimport (\n \"log/slog\"\n \"net/http\"\n)\nfunc f(r *http.Request) { slog.Info(\"msg\", \"auth\", r.Header.Get(\"Cookie\")) }", 1},
		{"struct field selector", "package x\nimport \"log\"\ntype cfg struct{ clientSecret string }\nfunc f(c cfg) { log.Print(c.clientSecret) }", 1},
		{"string concatenation", "package x\nimport \"log\"\nfunc f(token string) { log.Print(\"Bearer \" + token) }", 1},
		{"fmt.Errorf token", "package x\nimport \"fmt\"\nfunc f(token string) error { return fmt.Errorf(\"bad: %s\", token) }", 1},
		{"errors.New token", "package x\nimport \"errors\"\nfunc f(token string) error { return errors.New(token) }", 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := len(logSecretGuardScanSrc(t, tc.src))
			if got != tc.want {
				t.Fatalf("want %d finding(s), got %d lines=%v", tc.want, got, logSecretGuardFindingLines(logSecretGuardScanSrc(t, tc.src)))
			}
		})
	}
}

func TestLogSecretGuardExemptions(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{"len", "package x\nimport \"log\"\nfunc f(token string) { log.Printf(\"len=%d\", len(token)) }"},
		{"not empty", "package x\nimport \"log\"\nfunc f(token string) { log.Print(token != \"\") }"},
		{"empty check", "package x\nimport \"log\"\nfunc f(token string) { log.Print(token == \"\") }"},
		{"has prefix", "package x\nimport (\n \"log\"\n \"strings\"\n)\nfunc f(token string) { log.Print(strings.HasPrefix(token, \"Bearer \")) }"},
		{"redact helper", "package x\nimport \"log\"\nfunc f(token string) { log.Print(redact(token)) }"},
		{"mask helper", "package x\nimport \"log\"\nfunc f(token string) { log.Print(maskToken(token)) }"},
		{"sanitize helper", "package x\nimport \"log\"\nfunc f(token string) { log.Print(sanitize(token)) }"},
		{"sha256 hash", "package x\nimport (\n \"log\"\n \"crypto/sha256\"\n)\nfunc f(token string) { log.Print(sha256.Sum256([]byte(token))) }"},
		{"hmac hash", "package x\nimport (\n \"log\"\n \"crypto/hmac\"\n \"crypto/sha256\"\n)\nfunc f(token string) { log.Print(hmac.New(sha256.New, []byte(token))) }"},
		{"percent t verb", "package x\nimport \"fmt\"\nfunc f(token string) { fmt.Printf(\"%t\", token) }"},
		{"static message", "package x\nimport \"fmt\"\nfunc f() error { return fmt.Errorf(\"missing API token\") }"},
		{"input tokens count", "package x\nimport \"log\"\nfunc f(inputTokens int) { log.Printf(\"%d\", inputTokens) }"},
		{"max tokens count", "package x\nimport \"log\"\nfunc f(maxTokens int) { log.Print(maxTokens) }"},
		{"prompt tokens count", "package x\nimport \"log\"\nfunc f(promptTokens int) { log.Print(promptTokens) }"},
		{"completion tokens count", "package x\nimport \"log\"\nfunc f(completionTokens int) { log.Print(completionTokens) }"},
		{"token count", "package x\nimport \"log\"\nfunc f(tokenCount int) { log.Print(tokenCount) }"},
		{"bare tokens count", "package x\nimport \"log\"\nfunc f(tokens int) { log.Print(tokens) }"},
		{"token path", "package x\nimport \"log\"\nfunc f(tokenPath string) { log.Print(tokenPath) }"},
		{"api key file", "package x\nimport \"log\"\nfunc f(apiKeyFile string) { log.Print(apiKeyFile) }"},
		{"secret url", "package x\nimport \"log\"\nfunc f(secretURL string) { log.Print(secretURL) }"},
		{"token id", "package x\nimport \"log\"\nfunc f(tokenID string) { log.Print(tokenID) }"},
		{"key name", "package x\nimport \"log\"\nfunc f(apiKeyName string) { log.Print(apiKeyName) }"},
		{"env name constant", "package x\nimport \"log\"\nconst EnvToken = \"SOME_TOKEN\"\nfunc f() { log.Print(EnvToken) }"},
		{"has token bool", "package x\nimport \"log\"\nfunc f(hasToken bool) { log.Print(hasToken) }"},
		{"is secret bool", "package x\nimport \"log\"\nfunc f(isSecret bool) { log.Print(isSecret) }"},
		{"auth header name", "package x\nimport \"log\"\nfunc f(authHeader string) { log.Print(authHeader) }"},
		{"token expiry", "package x\nimport \"log\"\nfunc f(tokenExpiry string) { log.Print(tokenExpiry) }"},
		{"expires at", "package x\nimport \"log\"\nfunc f(expiresAt string) { log.Print(expiresAt) }"},
		{"error sentinel", "package x\nimport (\n \"fmt\"\n \"errors\"\n)\nvar errCredential = errors.New(\"x\")\nfunc f() error { return fmt.Errorf(\"wrap: %w\", errCredential) }"},
		{"err secret detected", "package x\nimport (\n \"fmt\"\n \"errors\"\n)\nvar ErrSecretDetected = errors.New(\"x\")\nfunc f() error { return fmt.Errorf(\"wrap: %w\", ErrSecretDetected) }"},
		{"page token cursor", "package x\nimport \"log\"\ntype page struct{ NextPageToken string }\nfunc f(p page) { log.Print(p.NextPageToken) }"},
		{"builder writer ignored", "package x\nimport (\n \"bytes\"\n \"fmt\"\n)\nfunc f(token string) { var b bytes.Buffer; fmt.Fprintf(&b, \"%s\", token) }"},
		{"err Error method", "package x\nimport \"fmt\"\nfunc f(err error) { fmt.Println(err.Error()) }"},
		{"http Error response", "package x\nimport (\n \"net/http\"\n \"fmt\"\n)\nfunc f(w http.ResponseWriter, token string) { http.Error(w, token, 400) }"},
		{"math Log", "package x\nimport (\n \"math\"\n \"fmt\"\n)\nfunc f() { fmt.Println(math.Log(2)) }"},
		{"json decoder tok", "package x\nimport (\n \"encoding/json\"\n \"fmt\"\n)\nfunc f(dec *json.Decoder) error { tok, err := dec.Token(); if err != nil { return err }; return fmt.Errorf(\"found %v\", tok) }"},
		{"replace mask", "package x\nimport (\n \"errors\"\n \"strings\"\n)\nfunc f(err error, apiKey string) error { return errors.New(strings.ReplaceAll(err.Error(), apiKey, \"[redacted]\")) }"},
		{"slog key without value", "package x\nimport \"log/slog\"\nfunc f() { slog.Info(\"msg\", \"token\") }"},
		{"slog literal value", "package x\nimport \"log/slog\"\nfunc f() { slog.Info(\"msg\", \"token\", \"static\") }"},
		{"slog non-sensitive key", "package x\nimport \"log/slog\"\nfunc f() { slog.Info(\"msg\", \"count\", inputTokens) }"},
		{"header read without sink", "package x\nimport \"net/http\"\nfunc f(r *http.Request) { _ = r.Header.Get(\"X-Api-Key\") }"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := logSecretGuardScanSrc(t, tc.src)
			if len(got) != 0 {
				t.Fatalf("expected no findings, got %v", logSecretGuardFindingLines(got))
			}
		})
	}
}

func TestLogSecretGuardBaselineEvaluation(t *testing.T) {
	findings := []Finding{
		{File: "extensions/a/a.go", Line: 1, Kind: logSecretGuardKindLeak},
		{File: "extensions/a/a.go", Line: 2, Kind: logSecretGuardKindLeak},
	}
	problems, notices := logSecretGuardEvaluateBaseline(findings, map[string]int{"extensions/a/a.go": 2})
	if len(problems) != 0 || len(notices) != 0 {
		t.Fatalf("at baseline: problems=%v notices=%v", problems, notices)
	}

	problems, _ = logSecretGuardEvaluateBaseline(findings, map[string]int{"extensions/a/a.go": 1})
	if len(problems) != 1 {
		t.Fatalf("over baseline: want 1 problem, got %v", problems)
	}

	_, notices = logSecretGuardEvaluateBaseline(findings, map[string]int{"extensions/a/a.go": 3})
	if len(notices) != 1 {
		t.Fatalf("under baseline: want 1 notice, got %v", notices)
	}
}

func TestLogSecretGuardBaselineDeltaDoesNotRise(t *testing.T) {
	prev := map[string]int{"extensions/a/a.go": 2, "extensions/b/b.go": 1}
	next := map[string]int{"extensions/a/a.go": 3, "extensions/b/b.go": 0}
	problems := EvaluateBaselineDelta(prev, next)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/a/a.go") {
		t.Fatalf("want one rise problem for a, got %v", problems)
	}
}

func TestLogSecretGuardScanSkipsTestsAndTestdata(t *testing.T) {
	root := t.TempDir()
	ext := filepath.Join(root, "extensions", "demo")
	if err := os.MkdirAll(filepath.Join(ext, "testdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	good := "package demo\nimport \"log\"\nfunc f(token string) { log.Print(token != \"\") }\n"
	bad := "package demo\nimport \"log\"\nfunc f(token string) { log.Print(token) }\n"
	for path, src := range map[string]string{
		filepath.Join(ext, "x.go"):                  good,
		filepath.Join(ext, "x_test.go"):             bad,
		filepath.Join(ext, "testdata", "z.go"):      bad,
		filepath.Join(ext, "testdata", "z_test.go"): bad,
	} {
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	findings, checked, err := logSecretGuardScanExtensionsDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 1 {
		t.Fatalf("want 1 checked non-test file, got %d", checked)
	}
	if len(findings) != 0 {
		t.Fatalf("expected only the safe file, got %v", findings)
	}
}

func TestLogSecretGuardKindConstant(t *testing.T) {
	if logSecretGuardKindLeak != FindingKind("log_secret_leak") {
		t.Fatalf("unexpected kind %q", logSecretGuardKindLeak)
	}
}
