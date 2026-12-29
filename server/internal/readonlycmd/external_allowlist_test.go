package readonlycmd_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"pgregory.net/rapid"
)

// allowFixture is a node-local workspace with a sibling manager state dir,
// a sibling ordinary directory and a workspace symlink escaping to state.
type allowFixture struct {
	root   string
	sub    string
	shared string
	state  string
	home   string
}

func newAllowFixture(t *testing.T) allowFixture {
	t.Helper()
	base := t.TempDir()
	f := allowFixture{
		root:   filepath.Join(base, "workspace"),
		sub:    filepath.Join(base, "workspace", "sub"),
		shared: filepath.Join(base, "shared"),
		state:  filepath.Join(base, "state"),
		home:   filepath.Join(base, "home"),
	}
	for _, d := range []string{f.root, f.sub, f.shared, f.state, f.home, filepath.Join(f.state, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{
		filepath.Join(f.state, "data.txt"):        "state",
		filepath.Join(f.state, "sub", "data.txt"): "state-sub",
		filepath.Join(f.shared, "notes.txt"):      "ok",
		filepath.Join(f.sub, "note.txt"):          "ok",
	} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Links inside the workspace that escape into the state dir.
	if err := os.Symlink("../state", filepath.Join(f.root, "escape")); err != nil {
		t.Fatal(err)
	}
	// A link to a subdirectory: a trailing "/.." must be resolved relative to
	// the link destination by the kernel, not lexically against the workspace.
	if err := os.Symlink("../state/sub", filepath.Join(f.root, "escape_sub")); err != nil {
		t.Fatal(err)
	}
	// A dangling link cannot be physically resolved.
	if err := os.Symlink("../state/future.txt", filepath.Join(f.root, "dangling")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", f.home)
	return f
}

func allowClassifier(prefixes [][]string) readonlycmd.ExternalClassifier {
	rules := make([]proto.ReadOnlyCLIRule, 0, len(prefixes))
	for _, prefix := range prefixes {
		rules = append(rules, proto.ReadOnlyCLIRule{Prefix: prefix})
	}
	lookPath := func(name string) (string, error) { return name, nil }
	return func(cmd string, args []string, cwd string) (bool, bool) {
		return secgate.MatchDispatchReadonlyRules(rules, cmd, args, lookPath)
	}
}

func runAllow(t *testing.T, f allowFixture, prefixes [][]string, command string) readonlycmd.Verdict {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return readonlycmd.EvaluateForDispatch(raw, f.root, allowClassifier(prefixes), f.state)
}

func TestExternalPrefixResolvesRelativeTraversal(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}

	denied := []string{
		"demo-cli show ../state/data.txt",
		"demo-cli show ../state/nested/deep.txt",
		"demo-cli show escape/data.txt",
		"demo-cli show escape",
		// Symlink component followed by "..": the kernel resolves ".." against
		// the link target (state/sub -> state), so this reaches state/data.txt.
		"demo-cli show escape_sub/../data.txt",
		// Dangling link and ".." through a missing component are unresolvable.
		"demo-cli show dangling",
		"demo-cli show missing/../../etc/passwd",
		"demo-cli show --write",
		// An env wrapper names the executable inside its arguments; the
		// wrapper word and assignments are not path operands, but the real
		// command's operands still go through the protected-path screen.
		"env LANG=C demo-cli show ../state/data.txt",
	}
	absState, err := filepath.Abs(filepath.Join(f.state, "data.txt"))
	if err != nil {
		t.Fatal(err)
	}
	denied = append(denied, "demo-cli show "+absState)
	if rel, relErr := filepath.Rel(f.root, "/etc/passwd"); relErr == nil && runtime.GOOS != "windows" {
		denied = append(denied, "demo-cli show "+rel)
	}
	for _, command := range denied {
		t.Run("deny/"+command, func(t *testing.T) {
			v := runAllow(t, f, prefixes, command)
			if v.Allowed {
				t.Fatalf("external prefix allowed protected path command %q: %+v", command, v)
			}
		})
	}

	allowed := []string{
		"demo-cli show notes.txt",
		"demo-cli show sub/note.txt",
		"demo-cli show ../shared/notes.txt",
		"demo-cli show --format json",
		"demo-cli show -o json",
		"demo-cli show v1.0..v2.0",
		"demo-cli show --url=https://example.com/v1/items",
		"env LANG=C demo-cli show notes.txt",
	}
	for _, command := range allowed {
		t.Run("allow/"+command, func(t *testing.T) {
			v := runAllow(t, f, prefixes, command)
			if !v.Allowed {
				t.Fatalf("ordinary read-only external command denied %q: %+v", command, v)
			}
		})
	}
}

// TestRapidExternalPrefixEscapeInvariant composes an escape root with a leaf
// drawn from a bounded grammar. Every generated operand must be resolved by
// cwd and symlink expansion and denied; the generator only produces escaping
// operands so the invariant cannot be vacuous.
func TestRapidExternalPrefixEscapeInvariant(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	roots := []string{"../state", "escape"}
	leaves := []string{"data.txt", "nested/deep.txt", ""}
	rapid.Check(t, func(rt *rapid.T) {
		root := rapid.SampledFrom(roots).Draw(rt, "escape-root")
		leaf := rapid.SampledFrom(leaves).Draw(rt, "leaf")
		arg := root
		if leaf != "" {
			arg = root + "/" + leaf
		}
		v := runAllow(t, f, prefixes, "demo-cli show "+arg)
		if v.Allowed {
			rt.Fatalf("escaping operand %q was allowed: %+v", arg, v)
		}
	})
}

// TestRapidExternalPrefixSafeInvariant draws ordinary workspace and sibling
// read operands that are neither protected nor state; every one must stay
// allowed so the resolver does not turn into a blanket ".." ban.
func TestRapidExternalPrefixSafeInvariant(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	operands := []string{
		"notes.txt",
		"sub/note.txt",
		"../shared/notes.txt",
		"--format json",
		"-o json",
		"--output=json",
		"v1.0..v2.0",
	}
	rapid.Check(t, func(rt *rapid.T) {
		operand := rapid.SampledFrom(operands).Draw(rt, "operand")
		v := runAllow(t, f, prefixes, "demo-cli show "+operand)
		if !v.Allowed {
			rt.Fatalf("ordinary operand %q denied: %+v", operand, v)
		}
	})
}

// TestWorkspaceReadAtExternalPrefixEnforcesRoot mirrors the strict-workspace
// gate in policy.resolve for the card/read-proof entry point.
func TestWorkspaceReadAtExternalPrefixEnforcesRoot(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	ext := allowClassifier(prefixes)
	run := func(command string) bool {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return readonlycmd.WorkspaceReadAt(raw, f.root, f.root, ext)
	}
	if run("demo-cli show sub/note.txt") != true {
		t.Fatal("workspace operand must stay proven inside the root")
	}
	if run("demo-cli show ../shared/notes.txt") != false {
		t.Fatal("strict workspace must deny an external command resolving outside root")
	}
}

// TestExternalPrefixIntactWordResolvesDelimitedPath pins that a path whose
// components contain a delimiter such as "@" is resolved as a whole instead of
// only by its fragments, so a symlink under "@scope" cannot escape.
func TestExternalPrefixIntactWordResolvesDelimitedPath(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	nodeModules := filepath.Join(f.root, "node_modules")
	if err := os.MkdirAll(nodeModules, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.state, filepath.Join(nodeModules, "@scope")); err != nil {
		t.Fatal(err)
	}
	denied := []string{
		"demo-cli show node_modules/@scope/data.txt",
		"demo-cli show --path=node_modules/@scope/data.txt",
	}
	for _, command := range denied {
		t.Run("deny/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				t.Fatalf("external prefix allowed delimited escape %q: %+v", command, v)
			}
		})
	}
	allowed := []string{
		"demo-cli show node_modules/other/data.txt",
		"demo-cli show --path=node_modules/other/data.txt",
	}
	for _, command := range allowed {
		t.Run("allow/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); !v.Allowed {
				t.Fatalf("ordinary delimited path denied %q: %+v", command, v)
			}
		})
	}
}

// TestExternalPrefixTildeForms covers bare "~", "~/..." and user-qualified tilde
// forms. User-qualified forms fail closed; bare "~" resolves to the user home.
func TestExternalPrefixTildeForms(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	for _, command := range []string{
		"demo-cli show ~root",
		"demo-cli show ~root/notes.txt",
		"demo-cli show ~+",
		"demo-cli show ~-",
		"demo-cli show ~nobody/notes.txt",
	} {
		t.Run("deny/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				t.Fatalf("user-qualified tilde allowed %q: %+v", command, v)
			}
		})
	}
	t.Run("bare-tilde-resolves-home", func(t *testing.T) {
		// With HOME pointing at the state directory, a bare "~" that is expanded
		// to the user home must be denied; treating it as cwd/~ would allow it.
		t.Setenv("HOME", f.state)
		if v := runAllow(t, f, prefixes, "demo-cli show ~"); v.Allowed {
			t.Fatalf("bare tilde resolved into state was allowed: %+v", v)
		}
	})
	t.Run("quoted-tilde-operands", func(t *testing.T) {
		t.Setenv("HOME", f.state)
		for _, command := range []string{"demo-cli show '~root'", "demo-cli show '~'"} {
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				t.Fatalf("quoted tilde operand allowed %q: %+v", command, v)
			}
		}
	})
	t.Run("strict-workspace-home", func(t *testing.T) {
		ext := allowClassifier(prefixes)
		for _, command := range []string{"demo-cli show ~", "demo-cli show ~/notes.txt"} {
			raw, err := json.Marshal(map[string]string{"command": command})
			if err != nil {
				t.Fatal(err)
			}
			if readonlycmd.WorkspaceReadAt(raw, f.root, f.root, ext) {
				t.Fatalf("strict workspace accepted home operand %q", command)
			}
		}
	})
}

// TestWorkspaceReadAtExternalPrefixMissingLeaf enforces strict workspace
// containment for a resolved path whose leaf does not exist yet, while keeping
// clearly non-path API tokens allowed.
func TestWorkspaceReadAtExternalPrefixMissingLeaf(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	ext := allowClassifier(prefixes)
	run := func(command string) bool {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return readonlycmd.WorkspaceReadAt(raw, f.root, f.root, ext)
	}
	for _, command := range []string{
		"demo-cli show ../shared/new.json",
		"demo-cli show ../shared/nested/deep.json",
		"demo-cli show /tmp/persona-external-missing/new.json",
	} {
		if run(command) {
			t.Fatalf("strict workspace accepted missing outside leaf %q", command)
		}
	}
	for _, command := range []string{
		"demo-cli show sub/new.json",
		"demo-cli show /persona-external-pseudo-path/me",
	} {
		if !run(command) {
			t.Fatalf("strict workspace denied safe missing operand %q", command)
		}
	}
}

// TestRapidExternalPrefixHardeningInvariants draws escaping delimited paths,
// user-qualified tilde forms, missing-leaf strict workspace paths, URL operands
// and UNC operands; escaping shapes must be denied and URLs must stay allowed.
func TestRapidExternalPrefixHardeningInvariants(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	nodeModules := filepath.Join(f.root, "node_modules")
	if err := os.MkdirAll(nodeModules, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.state, filepath.Join(nodeModules, "@scope")); err != nil {
		t.Fatal(err)
	}
	ext := allowClassifier(prefixes)
	workspaceRun := func(command string) bool {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return readonlycmd.WorkspaceReadAt(raw, f.root, f.root, ext)
	}
	rapid.Check(t, func(rt *rapid.T) {
		switch rapid.IntRange(0, 4).Draw(rt, "case") {
		case 0:
			leaf := rapid.SampledFrom([]string{"data.txt", "nested/deep.txt", "sub/data.txt"}).Draw(rt, "leaf")
			if v := runAllow(t, f, prefixes, "demo-cli show node_modules/@scope/"+leaf); v.Allowed {
				rt.Fatalf("delimited symlink escape allowed: %+v", v)
			}
		case 1:
			user := rapid.SampledFrom([]string{"root", "nobody", "daemon", "+", "-"}).Draw(rt, "user")
			command := "demo-cli show ~" + user
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				rt.Fatalf("user-qualified tilde allowed: %q %+v", command, v)
			}
		case 2:
			leaf := rapid.SampledFrom([]string{"new.json", "nested/deep.json", "missing.txt"}).Draw(rt, "leaf")
			command := "demo-cli show ../shared/" + leaf
			if workspaceRun(command) {
				rt.Fatalf("strict workspace accepted missing outside leaf: %q", command)
			}
		case 3:
			segs := rapid.SampledFrom([]string{"v1/items", "v2/data/records", "api/status"}).Draw(rt, "url-path")
			command := "demo-cli show --url=https://example.com/" + segs
			if v := runAllow(t, f, prefixes, command); !v.Allowed {
				rt.Fatalf("URL operand denied: %q %+v", command, v)
			}
		default:
			segs := rapid.SampledFrom([]string{"v1/items", "v2/data/records", "share/file"}).Draw(rt, "unc-path")
			command := "demo-cli show //example.com/" + segs
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				rt.Fatalf("UNC operand allowed: %q %+v", command, v)
			}
		}
	})
}

// TestExternalPrefixShortOptionCandidateBudgetFailsClosed pins that a
// short-option cluster with more attached candidates than the bounded check
// budget is denied instead of skipping unexamined suffixes.
func TestExternalPrefixShortOptionCandidateBudgetFailsClosed(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	longPrefix := "-" + strings.Repeat("a", 32)
	denied := []string{
		"demo-cli show " + longPrefix + "escape",
		"demo-cli show " + longPrefix + "escape/data.txt",
	}
	for _, command := range denied {
		t.Run("deny/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				t.Fatalf("over-budget short-option cluster was auto-allowed %q: %+v", command, v)
			}
		})
	}
	allowed := []string{
		"demo-cli show -freadme.txt",
		"demo-cli show -vf.readme.txt",
	}
	for _, command := range allowed {
		t.Run("allow/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); !v.Allowed {
				t.Fatalf("within-budget short-option cluster denied %q: %+v", command, v)
			}
		})
	}
}

// TestExternalDblSlashEscape verifies that a within-budget short-option
// attached value starting with "//" is not skipped as a URL authority: on
// Linux it is a local path that can reach a protected directory through a
// symlink, so it must be denied, while an actual HTTPS URL stays allowed.
func TestExternalDblSlashEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "space")
	state := filepath.Join(base, "st")
	home := filepath.Join(base, "hm")
	for _, d := range []string{root, state, home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(state, "data.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../st", filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	prefixes := [][]string{{"demo-cli", "show"}}
	ext := allowClassifier(prefixes)
	run := func(command string) readonlycmd.Verdict {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return readonlycmd.EvaluateForDispatch(raw, root, ext, state)
	}
	target := "/" + filepath.ToSlash(filepath.Join(root, "escape", "data.txt"))
	command := "demo-cli show -f" + target
	if v := run(command); v.Allowed {
		t.Fatalf("double-slash attached path bypassed symlink check %q: %+v", command, v)
	}
	if v := run("demo-cli show --url=https://example.com/v1/items"); !v.Allowed {
		t.Fatalf("ordinary HTTPS URL denied: %+v", v)
	}
}

// TestExternalFileURLSymlinkEscape pins that local file URLs do not receive the
// network URL authority exemption: a file URL reaching a protected directory
// through a workspace symlink must be denied, while an ordinary HTTPS URL stays
// allowed.
func TestExternalFileURLSymlinkEscape(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	absURL := "file://" + filepath.ToSlash(filepath.Join(f.root, "escape", "data.txt"))
	relURL := "file://escape/data.txt"
	hostURL := "file://" + strings.TrimPrefix(filepath.ToSlash(filepath.Join(f.root, "escape", "data.txt")), "/")
	for _, command := range []string{
		"demo-cli show " + absURL,
		"demo-cli show " + relURL,
		"demo-cli show --file=" + relURL,
		"demo-cli show " + hostURL,
	} {
		t.Run("deny/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				t.Fatalf("local file URL symlink escape allowed %q: %+v", command, v)
			}
		})
	}
	if v := runAllow(t, f, prefixes, "demo-cli show --url=https://example.com/v1/items"); !v.Allowed {
		t.Fatalf("ordinary HTTPS URL denied: %+v", v)
	}
}

func TestExternalSelectorsResolveAtEffectiveCWD(t *testing.T) {
	f := newAllowFixture(t)
	rules := []proto.ReadOnlyCLIRule{{Prefix: []string{"opsctl", "show"},
		AllowedLeadingValueFlags: []string{"--site"}, AllowedEnv: []string{"DEPLOY_ENV"}}}
	classify := func(cmd string, args []string, _ string) (bool, bool) {
		return secgate.MatchDispatchReadonlyRules(rules, cmd, args, nil)
	}
	for _, value := range []string{"dev", "escape", "escape/data.txt", "escape_sub/../data.txt", "dangling", "../state/data.txt", "%2e%2e/state/data.txt"} {
		for _, command := range []string{
			"opsctl --site " + value + " show", "opsctl --site=" + value + " show",
			"env DEPLOY_ENV=" + value + " opsctl show", "DEPLOY_ENV=" + value + " opsctl show",
			"cd sub && opsctl --site=../" + value + " show",
		} {
			raw, _ := json.Marshal(map[string]string{"command": command})
			v := readonlycmd.EvaluateForDispatch(raw, f.root, classify, f.state)
			bc := &proto.BoundaryConstraints{NoFileWrites: true}
			d := taskboundary.Evaluate(bc, f.home, f.root, f.root, "Bash", "", raw, nil, classify, f.state)
			if v.Allowed != (value == "dev") || d.Denied() == v.Allowed {
				t.Errorf("%q verdict=%+v boundary=%s", command, v, d.Reason())
			}
		}
	}
}

// TestExternalWindowsDriveDoubleSlashDenied verifies that single-letter Windows
// drive double-slash paths (such as "C://Users/Public/notes.txt") are never
// misclassified as network URLs and always undergo full boundary checks.
func TestExternalWindowsDriveDoubleSlashDenied(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	ext := allowClassifier(prefixes)
	workspaceRun := func(command string) bool {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return readonlycmd.WorkspaceReadAt(raw, f.root, f.root, ext)
	}

	denied := []string{
		"demo-cli show C://Users/Public/notes.txt",
		"demo-cli show c://Users/Public/notes.txt",
		"demo-cli show --path=C://Users/Public/notes.txt",
		"demo-cli show -f=c://Users/Public/notes.txt",
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("../state", filepath.Join(f.root, "C:")); err != nil {
			t.Fatal(err)
		}
		denied = append(denied, "demo-cli show C://data.txt")
	}
	for _, command := range denied {
		t.Run("deny/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				t.Fatalf("Windows drive double-slash path was allowed %q: %+v", command, v)
			}
			if workspaceRun(command) {
				t.Fatalf("strict workspace accepted Windows drive double-slash path %q", command)
			}
		})
	}

	allowed := []string{
		"demo-cli show https://example.com/v1/items",
		"demo-cli show --url=https://example.com/v1/items",
		"demo-cli show -u=https://example.com/v1/items",
	}
	for _, command := range allowed {
		t.Run("allow/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); !v.Allowed {
				t.Fatalf("ordinary network URL denied %q: %+v", command, v)
			}
			if !workspaceRun(command) {
				t.Fatalf("strict workspace denied ordinary network URL %q", command)
			}
		})
	}
}

// TestExternalPositionalAssignmentURLBypassDenied verifies that positional
// arguments containing "=https://..." are never treated as option URL
// assignments, that local symlink prefixes matching option or bare URL shapes
// force full physical resolution, and that smuggled double-slash fragments and
// non-network schemes remain denied.
func TestExternalPositionalAssignmentURLBypassDenied(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}

	// Use an isolated workspace without a separate "escape" symlink so this
	// subtest exercises whole-word resolution of "escape=https://data.txt"
	// through the "escape=https:" symlink rather than a fragment hit on "escape".
	t.Run("deny/positional-escape-equals-symlink", func(t *testing.T) {
		sf := newAllowFixture(t)
		if err := os.Remove(filepath.Join(sf.root, "escape")); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Symlink("../state", filepath.Join(sf.root, "escape=https:")); err != nil {
				t.Fatal(err)
			}
		}
		if v := runAllow(t, sf, prefixes, "demo-cli show escape=https://data.txt"); v.Allowed {
			t.Fatalf("positional assignment URL symlink escape was allowed: %+v", v)
		}
	})

	denied := []string{
		"demo-cli show path=https://example.com/v1/items",
		"demo-cli show -a/b=https://example.com/v1/items",
		"demo-cli show -=https://example.com/v1/items",
		"demo-cli show --=https://example.com/v1/items",
		"demo-cli show FILE://escape/data.txt",
		"demo-cli show --file=FILE://escape/data.txt",
		"demo-cli show ' https://example.com/v1/items'",
		"demo-cli show 'https://example.com/v1/items '",
		"demo-cli show '--url= https://example.com/v1/items'",
		"demo-cli show https://example.com/v1/items,//server/share",
		"demo-cli show https://example.com/v1/items,C://Users/Public/notes.txt",
		"demo-cli show https://example.com/v1/items,file://escape/data.txt",
		"demo-cli show unix:///var/run/docker.sock",
		"demo-cli show https:///tmp/escape/data.txt",
		"demo-cli show https://",
		"demo-cli show --url=https://",
	}
	for _, command := range denied {
		t.Run("deny/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				t.Fatalf("unsafe URL-shaped operand was allowed %q: %+v", command, v)
			}
		})
	}

	if runtime.GOOS != "windows" {
		for _, tc := range []struct {
			name    string
			link    string
			command string
		}{
			{
				name:    "short-option-symlink-prefix",
				link:    "-u=https:",
				command: "demo-cli show -u=https://data.txt",
			},
			{
				name:    "long-option-symlink-prefix",
				link:    "--url=https:",
				command: "demo-cli show --url=https://data.txt",
			},
			{
				name:    "bare-url-symlink-prefix",
				link:    "https:",
				command: "demo-cli show https://data.txt",
			},
			{
				name:    "option-value-symlink-prefix",
				link:    "https:",
				command: "demo-cli show --url=https://data.txt",
			},
			{
				name:    "percent-encoded-colon-symlink-prefix",
				link:    "https%3A",
				command: "demo-cli show https%3A//data.txt",
			},
			{
				name:    "percent-encoded-colon-single-slash",
				link:    "https%3A",
				command: "demo-cli show https%3A/data.txt",
			},
			{
				name:    "percent-encoded-colon-long-option-single-slash",
				link:    "https%3A",
				command: "demo-cli show --url=https%3A/data.txt",
			},
			{
				name:    "percent-encoded-colon-short-option-single-slash",
				link:    "https%3A",
				command: "demo-cli show -u=https%3A/data.txt",
			},
			{
				name:    "percent-encoded-colon-field-embedded",
				link:    "https%3A",
				command: "demo-cli show a,https%3A/data.txt",
			},
			{
				name:    "percent-encoded-colon-attached-short-option",
				link:    "https%3A",
				command: "demo-cli show -fhttps%3A/data.txt",
			},
			{
				name:    "percent-encoded-colon-after-network-url",
				link:    "https%3A",
				command: "demo-cli show https://example.com/v1,https%3A/data.txt",
			},
		} {
			t.Run("local-shadow/"+tc.name, func(t *testing.T) {
				sf := newAllowFixture(t)
				if err := os.Symlink("../state", filepath.Join(sf.root, tc.link)); err != nil {
					t.Fatal(err)
				}
				if v := runAllow(t, sf, prefixes, tc.command); v.Allowed {
					t.Fatalf("symlink-shadowed URL operand was allowed %q: %+v", tc.command, v)
				}
			})
		}
	}

	allowed := []string{
		"demo-cli show https://example.com/v1/items",
		"demo-cli show --url=https://example.com/v1/items",
		"demo-cli show -u=https://example.com/v1/items",
		"demo-cli show -url=https://example.com/v1/items",
		"demo-cli show '--api.endpoint=https://example.com/v1/items?page=2&limit=10'",
		"demo-cli show 'https://example.com/v1/items%20list?q=a%2Fb'",
		"demo-cli show --url=https://example.com/v1/items%20list",
	}
	for _, command := range allowed {
		t.Run("allow/"+command, func(t *testing.T) {
			if v := runAllow(t, f, prefixes, command); !v.Allowed {
				t.Fatalf("ordinary network URL operand denied %q: %+v", command, v)
			}
		})
	}
}

// TestRapidExternalURLSchemeAndOptionBoundaries tests across randomized inputs
// that Windows drive double-slash paths, positional assignment URLs, smuggled
// double-slash fragments and non-network schemes are always denied while valid
// network URLs and "-" option URL assignments remain allowed.
func TestRapidExternalURLSchemeAndOptionBoundaries(t *testing.T) {
	f := newAllowFixture(t)
	prefixes := [][]string{{"demo-cli", "show"}}
	positionalFix := newAllowFixture(t)
	if err := os.Remove(filepath.Join(positionalFix.root, "escape")); err != nil {
		t.Fatal(err)
	}
	shadowNames := []string{"-u=https:", "--url=https:", "https:", "https%3A"}
	shadowFixtures := make(map[string]allowFixture, len(shadowNames))
	if runtime.GOOS != "windows" {
		if err := os.Symlink("../state", filepath.Join(positionalFix.root, "escape=https:")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../state", filepath.Join(f.root, "C:")); err != nil {
			t.Fatal(err)
		}
		for _, shadow := range shadowNames {
			sf := newAllowFixture(t)
			if err := os.Symlink("../state", filepath.Join(sf.root, shadow)); err != nil {
				t.Fatal(err)
			}
			shadowFixtures[shadow] = sf
		}
	}
	ext := allowClassifier(prefixes)
	workspaceRun := func(command string) bool {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return readonlycmd.WorkspaceReadAt(raw, f.root, f.root, ext)
	}

	rapid.Check(t, func(rt *rapid.T) {
		switch rapid.IntRange(0, 4).Draw(rt, "case") {
		case 0:
			drive := rapid.StringMatching(`[A-Za-z]`).Draw(rt, "drive")
			optPrefix := rapid.SampledFrom([]string{"", "--path=", "-f="}).Draw(rt, "opt-prefix")
			tail := rapid.SampledFrom([]string{"Users/Public/notes.txt", "data.txt", "work/file.txt"}).Draw(rt, "tail")
			command := "demo-cli show " + optPrefix + drive + "://" + tail
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				rt.Fatalf("Windows drive double-slash path allowed: %q %+v", command, v)
			}
			if workspaceRun(command) {
				rt.Fatalf("strict workspace accepted Windows drive double-slash path: %q", command)
			}
		case 1:
			lhs := rapid.SampledFrom([]string{"escape", "target", "sub/escape", "-a/b", "-", "--"}).Draw(rt, "lhs")
			scheme := rapid.SampledFrom([]string{"http", "https", "ssh"}).Draw(rt, "scheme")
			tail := rapid.SampledFrom([]string{"data.txt", "example.com/v1/items"}).Draw(rt, "tail")
			command := "demo-cli show " + lhs + "=" + scheme + "://" + tail
			if v := runAllow(t, positionalFix, prefixes, command); v.Allowed {
				rt.Fatalf("positional or malformed assignment URL allowed: %q %+v", command, v)
			}
		case 2:
			bad := rapid.SampledFrom([]string{
				"file://escape/data.txt",
				"FILE://escape/data.txt",
				"--file=FILE://escape/data.txt",
				"https://example.com/v1/items,//server/share",
				"https://example.com/v1/items,C://Users/Public/notes.txt",
				"https://example.com/v1/items,file://escape/data.txt",
				"unix:///var/run/docker.sock",
				"https:///tmp/escape/data.txt",
				"' https://example.com/v1/items'",
				"'https://example.com/v1/items '",
			}).Draw(rt, "smuggled-url")
			command := "demo-cli show " + bad
			if v := runAllow(t, f, prefixes, command); v.Allowed {
				rt.Fatalf("smuggled or non-network URL allowed: %q %+v", command, v)
			}
		case 3:
			if runtime.GOOS == "windows" {
				return
			}
			shadow := rapid.SampledFrom(shadowNames).Draw(rt, "shadow")
			sf := shadowFixtures[shadow]
			var arg string
			if shadow == "https%3A" {
				sep := rapid.SampledFrom([]string{"/", "//"}).Draw(rt, "raw-sep")
				prefix := rapid.SampledFrom([]string{"", "--url=", "-u=", "a,", "-f", "https://example.com/v1,"}).Draw(rt, "raw-prefix")
				arg = prefix + shadow + sep + "data.txt"
			} else {
				arg = shadow + "//data.txt"
				if shadow == "https:" && rapid.Bool().Draw(rt, "via-opt") {
					arg = "--url=" + arg
				}
			}
			command := "demo-cli show " + arg
			if v := runAllow(t, sf, prefixes, command); v.Allowed {
				rt.Fatalf("symlink-shadowed URL allowed: %q %+v", command, v)
			}
		default:
			scheme := rapid.SampledFrom([]string{"http", "https", "ssh", "s3", "wss"}).Draw(rt, "scheme")
			optPrefix := rapid.SampledFrom([]string{"", "--url=", "-u=", "--api-endpoint=", "-url="}).Draw(rt, "opt-prefix")
			segs := rapid.SampledFrom([]string{"v1/items", "v2/data/records", "api/status", "v1/items%20list"}).Draw(rt, "url-path")
			command := "demo-cli show " + optPrefix + scheme + "://example.com/" + segs
			if v := runAllow(t, f, prefixes, command); !v.Allowed {
				rt.Fatalf("ordinary network URL denied: %q %+v", command, v)
			}
			if !workspaceRun(command) {
				rt.Fatalf("strict workspace denied ordinary network URL: %q", command)
			}
		}
	})
}
