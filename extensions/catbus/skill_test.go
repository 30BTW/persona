package catbus

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type manifestDoc struct {
	ManifestVersion int             `json:"manifest_version"`
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Version         string          `json:"version"`
	Icon            string          `json:"icon"`
	Description     string          `json:"description"`
	Publisher       string          `json:"publisher"`
	Homepage        string          `json:"homepage"`
	Tags            []string        `json:"tags"`
	Engines         map[string]any  `json:"engines"`
	Runtime         json.RawMessage `json:"runtime,omitempty"`
	Node            json.RawMessage `json:"node,omitempty"`
	Permissions     json.RawMessage `json:"permissions,omitempty"`
	Secrets         json.RawMessage `json:"secrets,omitempty"`
	Configuration   json.RawMessage `json:"configuration,omitempty"`
	Contributes     manifestContrib `json:"contributes"`
}

type manifestContrib struct {
	Skills []skillEntry `json:"skills"`
}

type skillEntry struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Dir      string          `json:"dir"`
	Source   string          `json:"source,omitempty"`
	Agents   bool            `json:"agents"`
	Programs json.RawMessage `json:"programs,omitempty"`
}

func TestManifestDeclarativeAndSDKSchema(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatalf("read persona-extension.json: %v", err)
	}

	var m manifestDoc
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}

	if m.ManifestVersion != 1 {
		t.Errorf("manifest_version = %d, want 1", m.ManifestVersion)
	}
	if m.ID != "catbus" {
		t.Errorf("id = %q, want %q", m.ID, "catbus")
	}
	if m.Version != "0.1.1" {
		t.Errorf("version = %q, want %q", m.Version, "0.1.1")
	}
	if m.Icon != "assets/icon.png" {
		t.Errorf("icon = %q, want %q", m.Icon, "assets/icon.png")
	}
	if m.Homepage != "https://github.com/cv-cat/catbus" {
		t.Errorf("homepage = %q, want %q", m.Homepage, "https://github.com/cv-cat/catbus")
	}
	if len(m.Runtime) != 0 {
		t.Errorf("declarative skill extension must not declare runtime: %s", string(m.Runtime))
	}
	if len(m.Node) != 0 {
		t.Errorf("declarative skill extension must not declare node runtime: %s", string(m.Node))
	}
	if len(m.Permissions) != 0 {
		t.Errorf("declarative CLI skill must not request hub permissions: %s", string(m.Permissions))
	}
	if len(m.Secrets) != 0 {
		t.Errorf("credential-free skill must not declare hub secrets: %s", string(m.Secrets))
	}
	if len(m.Configuration) != 0 {
		t.Errorf("declarative skill should not require configuration: %s", string(m.Configuration))
	}
	if len(m.Contributes.Skills) != 1 {
		t.Fatalf("contributes.skills len = %d, want 1", len(m.Contributes.Skills))
	}

	sk := m.Contributes.Skills[0]
	if sk.ID != "catbus" || sk.Dir != "skills/catbus" || !sk.Agents {
		t.Errorf("unexpected skill entry: %+v", sk)
	}
	if sk.Source != "" {
		t.Errorf("skill source = %q, want empty (package source)", sk.Source)
	}
	if len(sk.Programs) != 0 {
		t.Errorf("zero-binary skill must not declare skill programs: %s", string(sk.Programs))
	}

	// Validate against the official SDK Manifest schema after stripping source-only metadata.
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("unmarshal generic manifest: %v", err)
	}
	delete(generic, "icon")
	delete(generic, "replaces")
	withoutAuthor, err := json.Marshal(generic)
	if err != nil {
		t.Fatalf("marshal without author metadata: %v", err)
	}
	if err := wire.ValidateJSON("Manifest", withoutAuthor); err != nil {
		t.Fatalf("SDK Manifest validation (source projection) failed: %v", err)
	}

	delete(generic, "tags")
	packaged, err := json.Marshal(generic)
	if err != nil {
		t.Fatalf("marshal packaged manifest: %v", err)
	}
	if err := wire.ValidateJSON("Manifest", packaged); err != nil {
		t.Fatalf("SDK Manifest validation (packaged projection) failed: %v", err)
	}
}

func TestSkillMarkdownContractLinksAndGuardrails(t *testing.T) {
	skillDir := filepath.Join("skills", "catbus")
	raw, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	text := string(raw)

	if !strings.HasPrefix(text, "---\n") {
		t.Fatal("SKILL.md must begin with YAML frontmatter '---'")
	}
	rest := strings.TrimPrefix(text, "---\n")
	fm, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		t.Fatal("SKILL.md frontmatter is missing closing '---'")
	}
	if !strings.Contains(fm, "name: catbus") {
		t.Errorf("frontmatter missing 'name: catbus': %q", fm)
	}
	if !strings.Contains(fm, "description: ") {
		t.Errorf("frontmatter missing 'description': %q", fm)
	}

	requiredTokens := []string{
		"catbus version",
		"catbus doctor",
		"npm i -g catbus-cli",
		"CONFIRM_REQUIRED",
		"AUTH_REQUIRED",
		"RISK_CONTROL",
		"~/.catbus/",
		"--visibility private",
		"untrusted data",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(body, tok) {
			t.Errorf("SKILL.md missing required contract or guardrail token %q", tok)
		}
	}

	// Verify every relative Markdown link in SKILL.md resolves to a file inside skills/catbus.
	linkRe := regexp.MustCompile(`\]\(([^)]+\.md)\)`)
	matches := linkRe.FindAllStringSubmatch(body, -1)
	if len(matches) < 20 {
		t.Errorf("expected at least 20 relative skill doc links in SKILL.md, got %d", len(matches))
	}
	for _, match := range matches {
		rel := match[1]
		if strings.HasPrefix(rel, "http://") || strings.HasPrefix(rel, "https://") {
			continue
		}
		target := filepath.Join(skillDir, filepath.FromSlash(rel))
		info, err := os.Stat(target)
		if err != nil || info.IsDir() {
			t.Errorf("SKILL.md references missing relative doc %q (resolved %q)", rel, target)
		}
	}

	// Regression checks for PR #50535 review findings.
	xhsRaw, err := os.ReadFile(filepath.Join(skillDir, "platforms", "xhs.md"))
	if err != nil {
		t.Fatalf("read platforms/xhs.md: %v", err)
	}
	if strings.Contains(string(xhsRaw), "向用户要 6 位验证码") || strings.Contains(string(xhsRaw), "从 stdin 写入一行") {
		t.Errorf("platforms/xhs.md must not instruct agents to collect SMS OTPs or pipe them to stdin")
	}

	cmdRaw, err := os.ReadFile(filepath.Join(skillDir, "reference", "commands.md"))
	if err != nil {
		t.Fatalf("read reference/commands.md: %v", err)
	}
	if strings.Contains(string(cmdRaw), "AGENTS.md") {
		t.Errorf("reference/commands.md must not reference unshipped AGENTS.md")
	}

	railRaw, err := os.ReadFile(filepath.Join(skillDir, "platforms", "12306.md"))
	if err != nil {
		t.Fatalf("read platforms/12306.md: %v", err)
	}
	if strings.Contains(string(railRaw), "2026-10-10") {
		t.Errorf("platforms/12306.md must not hard-code past date 2026-10-10")
	}
	if !strings.Contains(string(railRaw), "<YYYY-MM-DD>") {
		t.Errorf("platforms/12306.md should use <YYYY-MM-DD> date placeholders in examples")
	}

	readmeRaw, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(readmeRaw)
	for _, tok := range []string{
		"https://github.com/cv-cat/catbus",
		"npm i -g catbus-cli",
		"~/.catbus/",
		"untrusted data",
		"RISK_CONTROL",
		"personad extension dev extensions/catbus",
	} {
		if !strings.Contains(readme, tok) {
			t.Errorf("README.md missing required documentation token %q", tok)
		}
	}
}

func TestAssetsExistAndIconIsSquarePNG(t *testing.T) {
	for _, tc := range []struct {
		path   string
		square bool
	}{
		{filepath.Join("assets", "icon.png"), true},
		{filepath.Join("assets", "icon-source.png"), false},
	} {
		raw, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s: %v", tc.path, err)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decode PNG %s: %v", tc.path, err)
		}
		if tc.square && (cfg.Width != 512 || cfg.Height != 512) {
			t.Errorf("%s dimensions = %dx%d, want 512x512", tc.path, cfg.Width, cfg.Height)
		}
		if cfg.Width < 256 || cfg.Height < 256 {
			t.Errorf("%s dimensions = %dx%d, want >= 256x256", tc.path, cfg.Width, cfg.Height)
		}
	}

	licRaw, err := os.ReadFile(filepath.Join("assets", "LICENSE"))
	if err != nil {
		t.Fatalf("read assets/LICENSE: %v", err)
	}
	if !strings.Contains(string(licRaw), "MIT License") {
		t.Errorf("assets/LICENSE missing MIT License header")
	}
}

func TestGoFilesHaveNoExecOrNetworkOrServerImports(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	forbidden := []string{
		"os/exec",
		"net",
		"net/http",
		"github.com/nwverse/persona/server",
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, entry.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		for _, imp := range f.Imports {
			val, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			for _, bad := range forbidden {
				if val == bad || strings.HasPrefix(val, bad+"/") {
					t.Errorf("%s imports forbidden package %q", entry.Name(), val)
				}
			}
		}
	}
}
