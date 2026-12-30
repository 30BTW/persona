// Package manifests holds the checks every extension's manifest gets, whether or not the extension has a program
// and tests of its own: each extensions/<id>/persona-extension.json against the SDK's Manifest schema.
package manifests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// TestManifests validates source-owned icon metadata locally, then removes icon and
// replaces before SDK validation. Only tags are additionally removed at runtime.
// Every other unknown field still fails the unmodified copied SDK at every depth.
func TestManifests(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "extensions", "*", "persona-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no extensions/*/persona-extension.json")
	}
	for _, p := range paths {
		t.Run(filepath.Base(filepath.Dir(p)), func(t *testing.T) {
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateIconMetadata(t, raw); err != nil {
				t.Errorf("%s, author metadata: %v", p, err)
			}
			if err := wire.ValidateJSON("Manifest", withoutAuthorMetadata(t, raw)); err != nil {
				t.Errorf("%s: %v", p, err)
			}
			if err := wire.ValidateJSON("Manifest", packaged(t, raw)); err != nil {
				t.Errorf("%s, packaged: %v", p, err)
			}
		})
	}
}

// withoutAuthorMetadata keeps runtime fields strict without editing the copied SDK.
func withoutAuthorMetadata(t *testing.T, raw []byte) []byte {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "replaces")
	delete(m, "icon")
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// packaged matches the source-only field projection in scripts/manifest.py.
func packaged(t *testing.T, raw []byte) []byte {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "tags")
	delete(m, "replaces")
	delete(m, "icon")
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The repository owns this narrow metadata schema; the upstream SDK stays strict.
func validateIconMetadata(t *testing.T, raw []byte) error {
	t.Helper()
	if err := validateNoDuplicateJSONKeys(raw); err != nil {
		return err
	}
	schemaBytes, err := os.ReadFile(filepath.Join("..", "..", "schema", "extension", "author.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Replaces struct {
				Pattern string `json:"pattern"`
			} `json:"replaces"`
		} `json:"properties"`
		Defs struct {
			IconPath struct {
				Pattern   string `json:"pattern"`
				MaxLength int    `json:"maxLength"`
			} `json:"IconPath"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(schemaBytes, &schema); err != nil {
		t.Fatal(err)
	}
	var source map[string]json.RawMessage
	if err := json.Unmarshal(raw, &source); err != nil {
		return err
	}
	if icon, ok := source["icon"]; ok {
		if bytes.Equal(bytes.TrimSpace(icon), []byte("null")) {
			return fmt.Errorf("icon must be a string, got null")
		}
		var value string
		if err := json.Unmarshal(icon, &value); err != nil {
			return fmt.Errorf("icon must be a string: %w", err)
		}
		pattern := regexp.MustCompile(schema.Defs.IconPath.Pattern)
		if utf8.RuneCountInString(value) > schema.Defs.IconPath.MaxLength || !pattern.MatchString(value) {
			return fmt.Errorf("icon must be a clean assets/ PNG or SVG path")
		}
	}
	if replaces, ok := source["replaces"]; ok {
		if bytes.Equal(bytes.TrimSpace(replaces), []byte("null")) {
			return fmt.Errorf("replaces must be a string, got null")
		}
		var value string
		if err := json.Unmarshal(replaces, &value); err != nil {
			return fmt.Errorf("replaces must be a string: %w", err)
		}
		pattern := regexp.MustCompile(schema.Properties.Replaces.Pattern)
		if !pattern.MatchString(value) {
			return fmt.Errorf("replaces %q does not match author schema pattern", value)
		}
	}
	return nil
}

// validateNoDuplicateJSONKeys walks the raw JSON token stream and rejects any
// duplicate object key at any depth as well as trailing non-whitespace tokens.
func validateNoDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var walk func(pointer string) error
	walk = func(pointer string) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				key, _ := keyTok.(string)
				child := pointer + "/" + ccJSONPointerEscape(key)
				if seen[key] {
					return fmt.Errorf("duplicate JSON key at %s", child)
				}
				seen[key] = true
				if err := walk(child); err != nil {
					return err
				}
			}
			_, err := dec.Token() // closing '}'
			return err
		case '[':
			for i := 0; dec.More(); i++ {
				if err := walk(pointer + "/" + strconv.Itoa(i)); err != nil {
					return err
				}
			}
			_, err := dec.Token() // closing ']'
			return err
		}
		return nil
	}
	if err := walk(""); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}

func TestAuthorIconMetadata(t *testing.T) {
	for _, value := range []any{"assets/icon.png", "assets/brand/icon.svg"} {
		raw, _ := json.Marshal(map[string]any{"icon": value})
		if err := validateIconMetadata(t, raw); err != nil {
			t.Errorf("%v: %v", value, err)
		}
	}
	for _, value := range []any{nil, false, 1, "", "icon.png", "assets/../icon.png", "assets//icon.png", "assets/icon.gif", "assets/.hidden.svg", "https://example.com/icon.png"} {
		raw, _ := json.Marshal(map[string]any{"icon": value})
		if err := validateIconMetadata(t, raw); err == nil {
			t.Errorf("accepted invalid icon %v", value)
		}
	}
}

func TestAuthorReplacesMetadata(t *testing.T) {
	for _, value := range []string{"legacy-ext", "v2", "old-name-1"} {
		raw, _ := json.Marshal(map[string]any{"replaces": value})
		if err := validateIconMetadata(t, raw); err != nil {
			t.Errorf("valid replaces %q rejected: %v", value, err)
		}
	}
	for _, value := range []any{nil, false, 123, "", "UPPER", "has_underscore", "-leading", "trailing-", "double--dash", "../escape"} {
		raw, _ := json.Marshal(map[string]any{"replaces": value})
		if err := validateIconMetadata(t, raw); err == nil {
			t.Errorf("accepted invalid replaces %v", value)
		}
	}
}

func TestAuthorMetadataRejectsDuplicateKeys(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"duplicate icon", `{"icon":"../escape.png","icon":"assets/icon.png"}`},
		{"duplicate replaces", `{"replaces":"../bad","replaces":"old-id"}`},
		{"duplicate nested key", `{"contributes":{"api":[{"id":"a","id":"b"}]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateIconMetadata(t, []byte(tc.raw)); err == nil {
				t.Fatalf("accepted manifest with duplicate keys: %s", tc.raw)
			}
		})
	}
}

func TestUnknownRuntimeFieldsRemainStrict(t *testing.T) {
	raw := []byte(`{"manifest_version":1,"id":"example","version":"0.1.0","name":"Example","icon":"assets/icon.svg","unknown_runtime_field":true}`)
	if err := wire.ValidateJSON("Manifest", withoutAuthorMetadata(t, raw)); err == nil {
		t.Fatal("source metadata projection accepted an unknown runtime field")
	}
	if err := wire.ValidateJSON("Manifest", packaged(t, raw)); err == nil {
		t.Fatal("packaged projection accepted an unknown runtime field")
	}
}

// Every native extension must project its source metadata before serving a raw
// manifest or giving it to the strict copied SDK's conformance checker.
func TestEmbeddedGoManifestsHaveRuntimeProjection(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "extensions", "*", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, path := range paths {
		hasEmbed, err := checkEmbeddedGoManifestProjection(path, nil)
		if err != nil {
			t.Errorf("%s: %v", path, err)
		}
		if hasEmbed {
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no native embedded manifests were checked")
	}
}

func checkEmbeddedGoManifestProjection(path string, src any) (bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ParseComments)
	if err != nil {
		return false, err
	}
	var embedded []string
	projected := false
	for _, declaration := range file.Decls {
		gen, ok := declaration.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			docGroups := []*ast.CommentGroup{value.Doc}
			if len(gen.Specs) == 1 {
				docGroups = append(docGroups, gen.Doc)
			}
			for _, group := range docGroups {
				if group == nil {
					continue
				}
				for _, comment := range group.List {
					if embedDirectiveTargetsManifest(comment.Text) {
						if len(value.Names) != 1 {
							return true, fmt.Errorf("ambiguous embedded manifest")
						}
						embedded = append(embedded, value.Names[0].Name)
					}
				}
			}
			if len(value.Names) != 1 || value.Names[0].Name != "manifest" || len(value.Values) != 1 {
				continue
			}
			call, ok := value.Values[0].(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				continue
			}
			argument, ok := call.Args[0].(*ast.Ident)
			if !ok || argument.Name != "authorManifest" {
				continue
			}
			switch function := call.Fun.(type) {
			case *ast.Ident:
				projected = function.Name == "packagedManifest"
			case *ast.SelectorExpr:
				qualifier, ok := function.X.(*ast.Ident)
				projected = ok && qualifier.Name == "pluginkit" && function.Sel.Name == "PackagedManifest"
			}
		}
	}
	if len(embedded) == 0 {
		return false, nil
	}
	for _, name := range embedded {
		if name != "authorManifest" {
			return true, fmt.Errorf("embedded source manifest var %q must be named authorManifest and have an explicit runtime projection", name)
		}
	}
	if !projected {
		return true, fmt.Errorf("embedded source manifest must have an explicit runtime projection")
	}
	return true, nil
}

func embedDirectiveTargetsManifest(commentText string) bool {
	rest, ok := strings.CutPrefix(commentText, "//go:embed")
	if !ok || len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') {
		return false
	}
	for _, field := range strings.Fields(rest) {
		if unquoted, err := strconv.Unquote(field); err == nil {
			field = unquoted
		}
		if field == "persona-extension.json" {
			return true
		}
	}
	return false
}

func TestEmbeddedGoManifestProjectionGroupedVar(t *testing.T) {
	t.Run("grouped var without projection fails", func(t *testing.T) {
		src := `package main
import _ "embed"
var (
	//go:embed persona-extension.json
	rawManifest []byte
)
`
		checked, err := checkEmbeddedGoManifestProjection("grouped.go", src)
		if !checked || err == nil {
			t.Fatalf("expected grouped var without projection to fail, got checked=%v err=%v", checked, err)
		}
	})

	t.Run("grouped var with projection passes", func(t *testing.T) {
		src := `package main
import _ "embed"
var (
	//go:embed assets persona-extension.json
	authorManifest []byte
	manifest       = pluginkit.PackagedManifest(authorManifest)
)
`
		checked, err := checkEmbeddedGoManifestProjection("grouped_ok.go", src)
		if !checked || err != nil {
			t.Fatalf("expected grouped var with projection to pass, got checked=%v err=%v", checked, err)
		}
	})
}
