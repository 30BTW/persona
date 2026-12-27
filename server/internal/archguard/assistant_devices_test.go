package archguard

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// assistantRootDir is the assistant root package's directory, from this one.
var assistantRootDir = filepath.Join("..", "assistant")

// The models component (internal/assistant/models, #23574) reaches the devices through its Host's DeviceLayer, which
// is the same wrapper: a type assertion on it misses the same capabilities. So does one on the Host's Nodes in the
// BotMux Owner Union ID (internal/assistant/botmuxowner), on the Host's Devs in the auth relay (authrelay), on the
// devs of the node adapters (nodeadapters), in the agents switch (agentswitch), in the supervision instructions
// (task/supervisionpolicy; their Hosts' NodeReady and NodeAnnounced ask the physical devices) or in the Agents display
// settings (agentprefs), all once root code.
func TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(assistantRootDir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"models", "botmuxowner", "authrelay", "nodeadapters", "agentswitch", "task/supervisionpolicy", "agentprefs"} {
		component, err := filepath.Glob(filepath.Join(assistantRootDir, dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, component...)
	}
	if len(files) < 100 {
		t.Fatalf("found %d source files under %s", len(files), assistantRootDir)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			a, ok := n.(*ast.TypeAssertExpr)
			if !ok {
				return true
			}
			if call, ok := a.X.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "DeviceLayer" {
					t.Errorf("%s: a type assertion on the Host's DeviceLayer misses what logicalDevices does not promote: assert on the Host's PhysicalDeviceLayer()", fset.Position(a.Pos()))
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Nodes" || sel.Sel.Name == "Devs") {
					t.Errorf("%s: a type assertion on the Host's %s misses what logicalDevices does not promote: "+
						"give the Host a method that asks the physical devices", fset.Position(a.Pos()), sel.Sel.Name)
				}
				return true
			}
			sel, ok := a.X.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "devs" {
				return true
			}
			if star, ok := a.Type.(*ast.StarExpr); ok {
				id, alias := star.X.(*ast.Ident) // the wrapper by the root's alias, or by its logicalhistory name (#35687)
				if moved, ok := star.X.(*ast.SelectorExpr); alias && id.Name == "logicalDevices" || ok && moved.Sel.Name == "LogicalDevices" {
					return true
				}
			}
			t.Errorf("%s: a type assertion on devs misses what logicalDevices does not promote: assert on s.physicalDevices()", fset.Position(a.Pos()))
			return true
		})
	}
}

// #18578 compile-time gate: PhysicalCtx composite literals may only live in physical_ctx.go so no caller
// can mint an unleased PhysicalCtx to bypass logicalPhysical's boundary checks.
func TestPhysicalCtxIsTheOnlyRouteToANode(t *testing.T) {
	entries, err := os.ReadDir(assistantRootDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 100 {
		t.Fatalf("found %d entries under %s", len(entries), assistantRootDir)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || name == "physical_ctx.go" {
			continue
		}
		src, err := os.ReadFile(filepath.Join(assistantRootDir, name))
		if err == nil && !bytes.Contains(src, []byte("PhysicalCtx")) {
			continue // a PhysicalCtx composite literal names its type: a file without the word has none
		}
		file, err := parser.ParseFile(fset, filepath.Clean(name), src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if id, ok := cl.Type.(*ast.Ident); ok && id.Name == "PhysicalCtx" {
				pos := fset.Position(cl.Pos())
				t.Errorf("%s:%d: PhysicalCtx composite literal is only allowed in physical_ctx.go", pos.Filename, pos.Line)
			}
			return true
		})
	}
}
