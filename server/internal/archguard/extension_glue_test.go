package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type extensionGlue struct {
	names, standard, ports, references, businessFiles []string
}

func scanExtensionGlue(t *testing.T, pkg string, files map[string][]byte) extensionGlue {
	t.Helper()
	var glue extensionGlue
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkg, name), files[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		switch pkg {
		case "builtinext":
			glue.builtinextExports(file)
			continue
		case "extmgr":
			for _, prefix := range []string{"cache_monitor", "github", "imessage", "iphone", "lark", "mail", "voice", "volc"} {
				if strings.HasPrefix(filepath.Base(name), prefix) {
					glue.businessFiles = append(glue.businessFiles, name)
					break
				}
			}
			if count := legacyBuiltinextRefs(t, name, file); count > 0 {
				glue.references = append(glue.references, fmt.Sprintf("%s %d", name, count))
			}
			continue
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.TYPE {
				continue
			}
			for _, spec := range group.Specs {
				typ := spec.(*ast.TypeSpec)
				switch {
				case typ.Name.Name == "Host":
					glue.names = append(glue.names, modapiMethods(t, typ)...)
				case strings.HasSuffix(typ.Name.Name, "Port"):
					methods := modapiMethods(t, typ)
					slices.Sort(methods)
					row := append([]string{typ.Name.Name, strconv.Itoa(len(methods))}, methods...)
					glue.ports = append(glue.ports, strings.Join(row, " "))
				}
			}
		}
	}
	slices.Sort(glue.names)
	glue.names = slices.Compact(glue.names)
	slices.Sort(glue.standard)
	slices.Sort(glue.ports)
	return glue
}

var standardExtensionAPI = []string{
	"field DisableBuiltinHandoff", "field EnabledByDefault", "field Locales", "field Manifest",
	"field Module", "field Run", "field Subcommand", "field Summary",
	"func RegisterStandard", "func StandardExtensions", "struct StandardExtension",
}

var genericBuiltinext = map[string]string{
	"StandardExtension": "struct", "RegisterStandard": "func", "StandardExtensions": "func",
	"Program": "type", "AddProgram": "func", "ProgramOff": "func", "LookupProgram": "func", "ProgramUsage": "func",
}

func standardExtensionFields(body *ast.StructType) []string {
	var fields []string
	for _, field := range body.Fields.List {
		if len(field.Names) == 0 {
			fields = append(fields, "embedded "+receiverType(field.Type))
		}
		for _, name := range field.Names {
			if name.IsExported() {
				fields = append(fields, "field "+name.Name)
			}
		}
	}
	return fields
}

func (glue *extensionGlue) builtinextExports(file *ast.File) {
	record := func(kind string, name *ast.Ident) {
		if !name.IsExported() {
			return
		}
		entry := kind + " " + name.Name
		if genericBuiltinext[name.Name] == kind {
			if slices.Contains(standardExtensionAPI, entry) {
				glue.standard = append(glue.standard, entry)
			}
			return
		}
		glue.names = append(glue.names, entry)
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Recv == nil {
				record("func", decl.Name)
			} else if decl.Name.IsExported() && receiverType(decl.Recv.List[0].Type) == "StandardExtension" {
				glue.standard = append(glue.standard, "method "+decl.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if body, ok := spec.Type.(*ast.StructType); ok {
						record("struct", spec.Name)
						if spec.Name.Name == "StandardExtension" {
							glue.standard = append(glue.standard, standardExtensionFields(body)...)
						}
					} else {
						record("type", spec.Name)
					}
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						record(decl.Tok.String(), name)
					}
				}
			}
		}
	}
}

func legacyBuiltinextRefs(t *testing.T, name string, file *ast.File) int {
	t.Helper()
	count := 0
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path != modulePath+"internal/builtinext" {
			continue
		}
		alias := importLocalName(imp, path)
		if alias == "." {
			t.Fatalf("extmgr/%s: use a named builtinext import so legacy references can be counted", name)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if sel, ok := node.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == alias && genericBuiltinext[sel.Sel.Name] == "" {
					count++
				}
			}
			return true
		})
	}
	return count
}

func modapiMethods(t *testing.T, decl *ast.TypeSpec) []string {
	t.Helper()
	port, ok := decl.Type.(*ast.InterfaceType)
	if !ok {
		t.Fatalf("modapi.%s must declare its methods directly", decl.Name)
	}
	var methods []string
	for _, field := range port.Methods.List {
		if len(field.Names) == 0 {
			methods = append(methods, "embedded "+hostWidthTypeName(field.Type))
		} else {
			methods = append(methods, field.Names[0].Name)
		}
	}
	return methods
}

func extensionGlueLimits(t *testing.T, lines []string) map[string]int {
	t.Helper()
	limits := map[string]int{}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("expected a name and count in %q", line)
		}
		count, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatal(err)
		}
		limits[fields[0]] = count
		for _, method := range fields[2:] {
			limits[fields[0]+"."+method] = 1
		}
	}
	return limits
}

func extensionGlueAdded(t *testing.T, baseline string, now, base []string) []string {
	t.Helper()
	if baseline != "modapi_ports.txt" && baseline != "extmgr_builtinext.txt" {
		return missing(now, base)
	}
	current, previous := extensionGlueLimits(t, now), extensionGlueLimits(t, base)
	var added []string
	for _, key := range slices.Sorted(maps.Keys(current)) {
		if limit, ok := previous[key]; !ok || current[key] > limit {
			added = append(added, key)
		}
	}
	return added
}

func scanExtensionPackage(t *testing.T, root, pkg string) extensionGlue {
	t.Helper()
	dir := filepath.Join(root, pkg)
	files := readRootGoFiles(t, dir)
	if pkg == "extmgr" {
		// Keep paths relative to extmgr so a move cannot reuse a root file's allowance.
		maps.Copy(files, readHostWidthFiles(t, dir))
	}
	return scanExtensionGlue(t, pkg, files)
}

func TestExtensionGlueOnlyShrinks(t *testing.T) {
	mergeBase := domainMergeBase(t)
	root := filepath.Join(serverDir, "internal")
	modapi := scanExtensionPackage(t, root, "modapi")
	builtinext := scanExtensionPackage(t, root, "builtinext")
	extmgr := scanExtensionPackage(t, root, "extmgr")
	if !slices.Equal(builtinext.standard, standardExtensionAPI) {
		t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("builtinext standard API is frozen: added %q, missing %q",
			missing(builtinext.standard, standardExtensionAPI), missing(standardExtensionAPI, builtinext.standard)),
			"Restore the standard API and use the public SDK for new extensions"))
	}
	for _, guard := range []struct {
		pkg, baseline string
		got           []string
	}{
		{"modules", "internal_temp.txt", scanInternalTemp(t, os.DirFS(serverDir))},
		{"modapi", "modapi_host.txt", modapi.names},
		{"builtinext", "builtinext_providers.txt", builtinext.names},
		{"modapi", "modapi_ports.txt", modapi.ports},
		{"extmgr", "extmgr_builtinext.txt", extmgr.references},
		{"extmgr", "extmgr_business_files.txt", extmgr.businessFiles},
	} {
		t.Run(guard.pkg+"/"+guard.baseline, func(t *testing.T) {
			allowed := readList(t, guard.baseline)
			for _, name := range missing(guard.got, allowed) {
				t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("internal/%s: %q is not in testdata/%s", guard.pkg, name, guard.baseline),
					"Move extension logic behind the public SDK"))
			}
			for _, name := range missing(allowed, guard.got) {
				t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("testdata/%s still lists %s", guard.baseline, name),
					"Remove the obsolete entry so it cannot return"))
			}
			if base, ok := testdataAtBase(t, mergeBase, guard.baseline); ok {
				if added := extensionGlueAdded(t, guard.baseline, allowed, listLines(base)); len(added) > 0 {
					t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("testdata/%s adds %q", guard.baseline, added),
						"Revert new allowances and use the public SDK"))
				}
			}
		})
	}
}

func TestExtensionGlueMovedBusinessFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extmgr", "nested")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	const name = "voice_extra_windows.go"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("package nested"), 0644); err != nil {
		t.Fatal(err)
	}
	got := scanExtensionPackage(t, root, "extmgr")
	if added := missing(got.businessFiles, []string{name}); !slices.Equal(added, []string{"nested/" + name}) {
		t.Fatalf("business file moved into a subpackage: got %q", added)
	}
}

func TestPlantedExtensionGlue(t *testing.T) {
	t.Run("standard descriptor", func(t *testing.T) {
		got := scanExtensionGlue(t, "builtinext", map[string][]byte{
			"standard.go": []byte(`package builtinext
type StandardExtension struct {
	Module, Subcommand, Summary, Extra, private string
	Manifest []byte
	Locales map[string][]byte
	EnabledByDefault, DisableBuiltinHandoff bool
	*ExtraHooks
}
func RegisterStandard(StandardExtension) {}
func StandardExtensions() []StandardExtension { return nil }`),
			"hooks_windows.go": []byte(`package builtinext
func (StandardExtension) Read() {}
func (*StandardExtension) Write() {}
func (StandardExtension) privateHook() {}
func (Other) Unrelated() {}`),
			"fake_test.go": []byte(`package builtinext; func (StandardExtension) TestOnly() {}`),
		})
		want := []string{"embedded ExtraHooks", "field Extra", "method Read", "method Write"}
		if added := missing(got.standard, standardExtensionAPI); !slices.Equal(added, want) {
			t.Fatalf("descriptor additions: got %q, want %q", added, want)
		}
		if removed := missing(standardExtensionAPI, got.standard); !slices.Equal(removed, []string{"field Run"}) {
			t.Fatalf("descriptor removals: %q", removed)
		}
	})
	t.Run("port methods and embeds", func(t *testing.T) {
		got := scanExtensionGlue(t, "modapi", map[string][]byte{
			"ports.go": []byte(`package modapi
type (
	TaskPort interface { Read(); Add() }
	TodoPort interface { Read(); shared.More }
	Other interface { Unrelated() }
)`),
			"extra_test.go": []byte(`package modapi; type TestPort interface { TestOnly() }`),
		})
		allowed := []string{"TaskPort 1 Read", "TodoPort 1 Read"}
		want := []string{"TaskPort 2 Add Read", "TodoPort 2 Read embedded shared.More"}
		if added := missing(got.ports, allowed); !slices.Equal(added, want) {
			t.Fatalf("port changes: got %q, want %q", added, want)
		}
	})
	t.Run("manager business glue", func(t *testing.T) {
		got := scanExtensionGlue(t, "extmgr", map[string][]byte{
			"generic.go": []byte(`package extmgr
import "github.com/nwverse/persona/server/internal/builtinext"
var _ builtinext.StandardExtension
var _ builtinext.Program
func run() {
	builtinext.RegisterStandard(); builtinext.StandardExtensions()
	builtinext.AddProgram(); builtinext.ProgramOff(); builtinext.LookupProgram(); builtinext.ProgramUsage()
	_ = "builtinext.ProvideVoice()" // builtinext.ProvideVolc()
}`),
			"new.go": []byte(`package extmgr
import "github.com/nwverse/persona/server/internal/builtinext"
func add() { builtinext.ProvideVoice() }`),
			"voice_extra_darwin.go": []byte(`package extmgr
import legacy "github.com/nwverse/persona/server/internal/builtinext"
var _ legacy.Voice
func addMore() { legacy.ProvideVoice(); legacy.VolcSpeech() }`),
			"larkextra.go": []byte(`package extmgr`),
			"mail_test.go": []byte(`package extmgr; import "github.com/nwverse/persona/server/internal/builtinext"; var _ builtinext.Voice`),
		})
		if !slices.Equal(got.references, []string{"new.go 1", "voice_extra_darwin.go 3"}) {
			t.Fatalf("legacy references: %q", got.references)
		}
		if !slices.Equal(got.businessFiles, []string{"larkextra.go", "voice_extra_darwin.go"}) {
			t.Fatalf("business files: %q", got.businessFiles)
		}
	})
	t.Run("merge base", func(t *testing.T) {
		for _, test := range []struct {
			baseline, base, now string
			want                []string
		}{
			{"modapi_ports.txt", "TaskPort 1 Read", "TaskPort 2 Add Read", []string{"TaskPort", "TaskPort.Add"}},
			{"modapi_ports.txt", "TaskPort 1 Read", "TaskPort 1 Write", []string{"TaskPort.Write"}},
			{"modapi_ports.txt", "", "NewPort 0", []string{"NewPort"}},
			{"extmgr_builtinext.txt", "voice.go 1", "voice.go 2", []string{"voice.go"}},
			{"extmgr_builtinext.txt", "voice.go 1", "new.go 1", []string{"new.go"}},
			{"extmgr_business_files.txt", "voice.go", "voice.go\nvolc.go", []string{"volc.go"}},
			{"modapi_ports.txt", "TaskPort 2 Add Read\nTodoPort 1 Write", "TaskPort 1 Read", nil},
			{"extmgr_builtinext.txt", "voice.go 2", "voice.go 1", nil},
			{"extmgr_business_files.txt", "voice.go", "", nil},
		} {
			added := extensionGlueAdded(t, test.baseline, listLines(test.now), listLines(test.base))
			if !slices.Equal(added, test.want) {
				t.Errorf("%s from %q to %q: got %q, want %q", test.baseline, test.base, test.now, added, test.want)
			}
		}
	})
	t.Run("Host", func(t *testing.T) {
		got := scanExtensionGlue(t, "modapi", map[string][]byte{
			"host.go": []byte(`package modapi
type Host interface { Tasks() TaskPort; Weather() WeatherPort; ExtraPorts }
type Other interface { Unrelated() }`),
		})
		if added := missing(got.names, []string{"Tasks"}); !slices.Equal(added, []string{"Weather", "embedded ExtraPorts"}) {
			t.Fatalf("new Host ports: %q", added)
		}
	})
	t.Run("program APIs", func(t *testing.T) {
		got := scanExtensionGlue(t, "builtinext", map[string][]byte{
			"program.go": []byte(`package builtinext
type Program func()
func AddProgram() {}
func ProgramOff() {}
func LookupProgram() {}
func ProgramUsage() {}`),
		})
		if len(got.names) != 0 {
			t.Fatalf("generic APIs counted as glue: %q", got.names)
		}
	})
	t.Run("providers", func(t *testing.T) {
		got := scanExtensionGlue(t, "builtinext", map[string][]byte{
			"standard.go": []byte(`package builtinext
import "github.com/nwverse/persona/server/internal/moduleswitch"
type StandardExtension struct{}
func RegisterStandard(desc StandardExtension) {}
func StandardExtensions(switches moduleswitch.Set) []StandardExtension { return nil }`),
			"voice.go": []byte(`package builtinext; func ProvideVoice() {}`),
			"extra_windows.go": []byte(`package builtinext
type (Weather struct{}; WeatherView func(); WeatherAlias = Weather; private struct{})
type AddProgram struct{}
const WeatherID = "weather"
var privateValue, WeatherSource = 0, 1
func ProvideWeather() {}
func WeatherExtension() {}`),
			"fake_test.go": []byte(`package builtinext; func ProvideFake() {}`),
		})
		want := []string{"const WeatherID", "func ProvideWeather", "func WeatherExtension", "struct AddProgram",
			"struct Weather", "type WeatherAlias", "type WeatherView", "var WeatherSource"}
		if added := missing(got.names, []string{"func ProvideVoice"}); !slices.Equal(added, want) {
			t.Fatalf("new builtinext exports: got %q, want %q", added, want)
		}
	})
}
