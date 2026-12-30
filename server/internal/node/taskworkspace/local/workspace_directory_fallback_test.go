package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type directoryResolveHost struct {
	testHost
}

func (directoryResolveHost) ResolvePath(path string) string { return path }
func (directoryResolveHost) SessionScopeAllows(string) bool { return true }
func (directoryResolveHost) FolderKey(path string) string   { return path }

func TestWorkspaceResolveDirectoryFallback(t *testing.T) {
	dir := t.TempDir()
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	_, evalErr := filepath.EvalSymlinks(missing)
	if !errors.Is(evalErr, os.ErrNotExist) {
		t.Fatalf("EvalSymlinks(%q) = %v, want a missing-path error", missing, evalErr)
	}
	open := workspaceDirectoryFromHandle
	t.Cleanup(func() { workspaceDirectoryFromHandle = open })

	s := New(new(State), dir, dir, nil, false, directoryResolveHost{})
	for _, tc := range []struct {
		name, path, fallback string
		wantFallback         bool
		wantErr              error
	}{
		{name: "recovered", path: missing, fallback: canonical, wantFallback: true},
		{name: "failed", path: missing, wantFallback: true, wantErr: evalErr},
		{name: "existing", path: dir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			workspaceDirectoryFromHandle = func(path string) string {
				called = true
				if path != tc.path {
					t.Fatalf("fallback called with %q, want %q", path, tc.path)
				}
				return tc.fallback
			}
			w, err := s.ResolveWorkspace(directoryResolveHost{}, tc.path, false)
			if called != tc.wantFallback {
				t.Errorf("fallback called = %t, want %t", called, tc.wantFallback)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, os.ErrNotExist) || err.Error() != "resolve workspace directory: "+tc.wantErr.Error() {
					t.Fatalf("ResolveWorkspace = %v, want wrapped EvalSymlinks error %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || w.Cwd != canonical || w.ID != canonical || w.SourceID != canonical {
				t.Fatalf("ResolveWorkspace = %+v, %v, want path %q", w, err, canonical)
			}
		})
	}
}
