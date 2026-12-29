package inboxpolicy_test

import (
	"encoding/json"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	"pgregory.net/rapid"
)

// symlinkNotExistResolver mirrors Node.realPath when traversing an existing
// symlink parent into a not-yet-created file: it returns the resolved path
// alongside fs.ErrNotExist.
func symlinkNotExistResolver(linkPrefix, targetPrefix string) inboxpolicy.Resolver {
	return func(p string) (string, error) {
		clean := filepath.Clean(p)
		if rest, ok := strings.CutPrefix(clean, linkPrefix+"/"); ok {
			return filepath.Join(targetPrefix, rest), fs.ErrNotExist
		}
		if clean == linkPrefix {
			return targetPrefix, nil
		}
		return clean, nil
	}
}

func TestSharedMemoryPathDeniesNewFileThroughSymlinkWithErrNotExist(t *testing.T) {
	e := inboxpolicy.NewEngine(
		inboxpolicy.WithHome("/home/tester"),
		inboxpolicy.WithResolver(symlinkNotExistResolver("/work/proj/memlink", "/home/tester/.persona/assistant/memory")),
		inboxpolicy.WithMemoryPatterns(func(...string) []string {
			return []string{"/home/tester/.persona/assistant/memory/**"}
		}),
	)

	if !e.SharedMemoryPath("/work/proj/memlink/new-note.md", "/work/proj") {
		t.Fatal("SharedMemoryPath allowed new file through symlink when resolver returned (resolved, fs.ErrNotExist)")
	}
	payload, _ := json.Marshal(map[string]string{"file_path": "/work/proj/memlink/new-note.md"})
	if !e.RuntimePermissionMemoryDenied("Write", payload, "/work/proj", "") {
		t.Fatal("RuntimePermissionMemoryDenied allowed Write of new file through symlink into shared memory")
	}
}

func TestRuntimePermissionMemoryDeniedChecksPatternsAndMemoryBaseCwd(t *testing.T) {
	e := inboxpolicy.NewEngine(
		inboxpolicy.WithHome("/home/tester"),
		inboxpolicy.WithResolver(cleanResolver),
		inboxpolicy.WithMemoryPatterns(func(...string) []string {
			return []string{"/home/tester/.persona/assistant/memory/**", "/work/proj/.memory/**"}
		}),
	)

	cases := []struct {
		name    string
		tool    string
		input   map[string]any
		baseCwd string
		want    bool
	}{
		{
			name:    "glob absolute memory pattern",
			tool:    "Glob",
			input:   map[string]any{"pattern": "/home/tester/.persona/assistant/memory/*.md"},
			baseCwd: "/work/proj",
			want:    true,
		},
		{
			name:    "glob relative memory pattern",
			tool:    "Glob",
			input:   map[string]any{"pattern": ".memory/**/*.md"},
			baseCwd: "/work/proj",
			want:    true,
		},
		{
			name:    "grep glob targeting memory",
			tool:    "Grep",
			input:   map[string]any{"pattern": "token", "glob": ".memory/*.md"},
			baseCwd: "/work/proj",
			want:    true,
		},
		{
			name:    "glob with empty path inside memory baseCwd",
			tool:    "Glob",
			input:   map[string]any{"pattern": "*.md"},
			baseCwd: "/home/tester/.persona/assistant/memory",
			want:    true,
		},
		{
			name:    "grep literal text matching memory path outside memory",
			tool:    "Grep",
			input:   map[string]any{"pattern": "/home/tester/.persona/assistant/memory/MEMORY.md", "path": "/work/proj/src"},
			baseCwd: "/work/proj",
			want:    false,
		},
		{
			name:    "glob safe pattern in project root",
			tool:    "Glob",
			input:   map[string]any{"pattern": "src/**/*.go"},
			baseCwd: "/work/proj",
			want:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.input)
			if got := e.RuntimePermissionMemoryDenied(tc.tool, raw, tc.baseCwd, ""); got != tc.want {
				t.Fatalf("RuntimePermissionMemoryDenied(%s, %s, %q) = %v, want %v", tc.tool, string(raw), tc.baseCwd, got, tc.want)
			}
		})
	}
}

func TestRapidSharedMemorySymlinkAndGlobInvariants(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "100")
	e := inboxpolicy.NewEngine(
		inboxpolicy.WithHome("/home/tester"),
		inboxpolicy.WithResolver(symlinkNotExistResolver("/work/proj/memlink", "/home/tester/.persona/assistant/memory")),
		inboxpolicy.WithMemoryPatterns(func(...string) []string {
			return []string{"/home/tester/.persona/assistant/memory/**", "/work/proj/.memory/**"}
		}),
	)

	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.StringMatching(`[a-z0-9_]{1,8}\.md`).Draw(rt, "file")
		// Any not-yet-created file behind a symlink into shared memory must be denied.
		linkFile := "/work/proj/memlink/" + name
		if !e.SharedMemoryPath(linkFile, "/work/proj") {
			rt.Fatalf("SharedMemoryPath missed symlinked new file %q", linkFile)
		}

		// Any Glob pattern anchored inside shared memory (or via symlink) must be denied.
		memPat := rapid.SampledFrom([]string{
			"/home/tester/.persona/assistant/memory/" + name,
			"/home/tester/.persona/assistant/memory/*.md",
			"/work/proj/memlink/*.md",
			".memory/*.md",
			"memlink/" + name,
		}).Draw(rt, "mem_pat")
		rawMem, _ := json.Marshal(map[string]string{"pattern": memPat})
		if !e.RuntimePermissionMemoryDenied("Glob", rawMem, "/work/proj", "") {
			rt.Fatalf("Glob pattern %q targeting shared memory was allowed", memPat)
		}

		// Safe project globs stay allowed.
		safePat := "src/" + rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "dir") + "/*.go"
		rawSafe, _ := json.Marshal(map[string]string{"pattern": safePat})
		if e.RuntimePermissionMemoryDenied("Glob", rawSafe, "/work/proj", "") {
			rt.Fatalf("safe Glob pattern %q was falsely denied", safePat)
		}
	})
}
