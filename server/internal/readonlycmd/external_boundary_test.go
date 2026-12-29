package readonlycmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

// TestExternalPathResolvesSymlinkDotDotAtLinkDestination pins the kernel's
// "resolve the link first, then apply .." semantics. Lexical filepath.Join
// cleaning would collapse escape_sub/.. against the workspace and miss the
// state directory the link points into.
func TestExternalPathResolvesSymlinkDotDotAtLinkDestination(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	sub := filepath.Join(root, "sub")
	state := filepath.Join(base, "state")
	stateSub := filepath.Join(state, "sub")
	for _, d := range []string{sub, stateSub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sub, "note.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "data.txt"), []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../state/sub", filepath.Join(root, "escape_sub")); err != nil {
		t.Fatal(err)
	}
	policy := scope{root: root, home: base, state: []string{state}}

	if !policy.externalPathTouchProtected("escape_sub/../data.txt", root) {
		t.Fatal("symlink/.. escape into state must be denied")
	}
	if policy.externalPathTouchProtected("sub/note.txt", root) {
		t.Fatal("ordinary workspace operand must be allowed")
	}
}

// TestExternalPathFailClosedOnUnresolvable pins dangling links and ".." through
// a missing component as denials instead of the previous fail-open allow.
func TestExternalPathFailClosedOnUnresolvable(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	state := filepath.Join(base, "state")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../state/future.txt", filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	policy := scope{root: root, state: []string{state}}

	for _, candidate := range []string{"dangling", "missing/../../etc/passwd"} {
		if !policy.externalPathTouchProtected(candidate, root) {
			t.Fatalf("unresolvable operand %q must be denied", candidate)
		}
	}
}

// TestExternalPathStrictWorkspaceBoundary mirrors policy.resolve's
// strictWorkspace containment check for external verdicts.
func TestExternalPathStrictWorkspaceBoundary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := scope{root: root, strictWorkspace: true}

	if !policy.externalPathTouchProtected("../outside/notes.txt", root) {
		t.Fatal("strict workspace must deny an operand resolving outside root")
	}
	if policy.externalPathTouchProtected("notes.txt", root) {
		t.Fatal("missing leaf inside root must remain allowed")
	}
	// A missing absolute token can be an API endpoint ("/me"), not a file: the
	// existence-gated containment check must not treat it as a boundary escape.
	if policy.externalPathTouchProtected("/persona-external-pseudo-path/me", root) {
		t.Fatal("missing API-style absolute operand must not be treated as a file escape")
	}
}

// TestExternalPathScratchBoundary mirrors the scratch-state escape check for a
// symlink that is lexically inside root but physically outside it.
func TestExternalPathScratchBoundary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	state := filepath.Join(base, "state")
	for _, d := range []string{root, outside, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(root, "escape_out")); err != nil {
		t.Fatal(err)
	}
	policy := scope{
		root:         root,
		state:        []string{state},
		scratchState: state,
		logicalRoot:  root,
	}
	if !policy.externalPathTouchProtected("escape_out/notes.txt", root) {
		t.Fatal("scratch scope must deny a symlink resolving outside root")
	}
}

// TestExternalPathSpaceBoundary mirrors the cross-privacy-space isolation
// check using an identity-tracked sibling space.
func TestExternalPathSpaceBoundary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	other := filepath.Join(base, "spaces", "other")
	for _, d := range []string{root, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	notes := filepath.Join(other, "notes.txt")
	if err := os.WriteFile(notes, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity.SetTrackDirs(base, map[string]string{other: "qa-other"})
	t.Cleanup(func() { identity.SetTrackDirs(base, nil) })

	policy := scope{root: root, space: "qa-mine"}
	if !policy.externalPathTouchProtected(notes, root) {
		t.Fatal("an operand in another privacy space must be denied")
	}
	policy.space = "qa-other"
	if policy.externalPathTouchProtected(notes, root) {
		t.Fatal("an operand in the matching space must remain allowed")
	}
}

// TestExternalPathMissingLeafBoundaries verifies strict-workspace and scratch
// containment on resolved paths whose leaf does not exist yet.
func TestExternalPathMissingLeafBoundaries(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	state := filepath.Join(base, "state")
	for _, d := range []string{root, outside, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../outside", filepath.Join(root, "escape_out")); err != nil {
		t.Fatal(err)
	}
	strict := scope{root: root, strictWorkspace: true}
	if !strict.externalPathTouchProtected("../outside/new.json", root) {
		t.Fatal("strict workspace must deny a missing leaf resolving outside root")
	}
	if strict.externalPathTouchProtected("new.json", root) {
		t.Fatal("missing leaf inside root must remain allowed")
	}
	scratch := scope{root: root, state: []string{state}, scratchState: state, logicalRoot: root}
	if !scratch.externalPathTouchProtected("escape_out/new.json", root) {
		t.Fatal("scratch scope must deny a missing leaf reached through a symlink outside root")
	}
}

// TestExternalPathURLAuthorityAndUNC verifies that URL authority fragments and
// UNC candidates never reach local filesystem resolution. On Windows the former
// would be treated as a UNC path and trigger SMB probes.
func TestExternalPathURLAuthorityAndUNC(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	policy := scope{root: root, strictWorkspace: true}
	for _, candidate := range []string{"//example.com/v1/items", "//server/share"} {
		if !policy.externalPathTouchProtected(candidate, root) {
			t.Fatalf("UNC candidate %q must be rejected before resolution", candidate)
		}
	}
	if policy.externalArgsTouchProtected([]string{"demo-cli", "show", "--url=https://example.com/v1/items"}, root) {
		t.Fatal("URL operand must not be resolved as a local path")
	}
	if !policy.externalArgsTouchProtected([]string{"demo-cli", "show", "//example.com/v1/items"}, root) {
		t.Fatal("bare UNC operand must be denied")
	}
}

// TestExternalPathTildeForms covers bare "~", "~/..." and user-qualified tilde
// forms. User-qualified forms fail closed; bare "~" expands to the user home.
func TestExternalPathTildeForms(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	home := filepath.Join(base, "home")
	state := filepath.Join(base, "state")
	for _, d := range []string{root, home, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	policy := scope{root: root, home: home, state: []string{state}}
	for _, candidate := range []string{"~root", "~root/notes.txt", "~+", "~-", "~nobody"} {
		if !policy.externalPathTouchProtected(candidate, root) {
			t.Fatalf("user-qualified tilde %q must fail closed", candidate)
		}
	}
	if policy.externalPathTouchProtected("~/notes.txt", root) {
		t.Fatal("ordinary home operand must stay allowed in non-strict scope")
	}
	homeState := policy
	homeState.home = state
	if !homeState.externalPathTouchProtected("~", root) {
		t.Fatal("bare tilde resolving to state must be denied")
	}
	strict := policy
	strict.strictWorkspace = true
	if !strict.externalPathTouchProtected("~", root) {
		t.Fatal("strict workspace must deny bare tilde resolving outside root")
	}
	if !strict.externalPathTouchProtected("~/notes.txt", root) {
		t.Fatal("strict workspace must deny missing leaf under home outside root")
	}
}

// TestURLSchemeAndArgumentClassification pins the URL scheme and option
// assignment rules so Windows drive paths, positional "=" paths, whitespace-
// padded strings, local file URLs and empty-authority URLs are never classified
// as network URLs.
func TestURLSchemeAndArgumentClassification(t *testing.T) {
	notSchemes := []string{
		"",
		"C://Users/Public/notes.txt",
		"c://Users/Public/notes.txt",
		"a://foo",
		"Z://bar",
		"1a://foo",
		"+a://foo",
		" https://example.com/v1",
		"https://example.com/v1 ",
		"escape=https://data.txt",
	}
	for _, s := range notSchemes {
		if scheme, ok := urlSchemeOf(s); ok {
			t.Fatalf("urlSchemeOf(%q) = (%q, true), want false", s, scheme)
		}
	}

	notNetworkArgs := []string{
		"C://Users/Public/notes.txt",
		"c://Users/Public/notes.txt",
		"--path=C://Users/Public/notes.txt",
		"-f=c://Users/Public/notes.txt",
		"escape=https://data.txt",
		"url=https://example.com/v1/items",
		"-a/b=https://example.com/v1/items",
		"-=https://example.com/v1/items",
		"--=https://example.com/v1/items",
		"---url=https://example.com/v1/items",
		"file://escape/data.txt",
		"FILE://escape/data.txt",
		"--file=FILE://escape/data.txt",
		" https://example.com/v1/items",
		"https://example.com/v1/items ",
		"--url= https://example.com/v1/items",
		"https://",
		"--url=https://",
		"https:///etc/passwd",
		"unix:///var/run/docker.sock",
	}
	for _, arg := range notNetworkArgs {
		if isNetworkURLArgument(arg) {
			t.Fatalf("isNetworkURLArgument(%q) = true, want false", arg)
		}
	}

	notURLArgs := []string{
		"C://Users/Public/notes.txt",
		"c://Users/Public/notes.txt",
		"--path=C://Users/Public/notes.txt",
		"escape=https://data.txt",
		"url=https://example.com/v1/items",
		"-a/b=https://example.com/v1/items",
		"-=https://example.com/v1/items",
		"--=https://example.com/v1/items",
	}
	for _, arg := range notURLArgs {
		if scheme, ok := urlArgumentScheme(arg); ok {
			t.Fatalf("urlArgumentScheme(%q) = (%q, true), want false", arg, scheme)
		}
	}

	networkArgs := []string{
		"https://example.com/v1/items",
		"http://example.com/v1/items",
		"ssh://example.com/repo",
		"git+https://example.com/repo.git",
		"--url=https://example.com/v1/items",
		"-u=https://example.com/v1/items",
		"-url=https://example.com/v1/items",
		"--api-url=https://example.com/v1/items",
		"--api.endpoint=https://example.com/v1/items",
	}
	for _, arg := range networkArgs {
		if _, ok := urlArgumentScheme(arg); !ok {
			t.Fatalf("urlArgumentScheme(%q) = false, want true", arg)
		}
		if !isNetworkURLArgument(arg) {
			t.Fatalf("isNetworkURLArgument(%q) = false, want true", arg)
		}
	}
}
