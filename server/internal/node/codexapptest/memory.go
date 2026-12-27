package codexapptest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func readMemoryTrace(t *testing.T, dir, name string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatal(err)
	}
}

// CheckMemoryStart checks the actual thread/start request of the fake app server.
func CheckMemoryStart(t *testing.T, trace, memory string, inbox bool) {
	t.Helper()
	var req struct {
		Params struct{ DeveloperInstructions string }
	}
	readMemoryTrace(t, trace, "thread-start", &req)
	text := req.Params.DeveloperInstructions
	if inbox {
		for _, forbidden := range []string{"MEMORY.md", memory, "apply_patch", "memory that persists across conversations", "memory_remember"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("inbox developer instructions leaked %q", forbidden)
			}
		}
	} else if !strings.Contains(text, "MEMORY.md") || !strings.Contains(text, memory) {
		t.Error("ordinary developer instructions lost the memory index or directory")
	}
}

// CheckMemoryRoots checks the turn/start writable roots independently of the prompt.
func CheckMemoryRoots(t *testing.T, trace, memory string) {
	t.Helper()
	var req struct {
		Params struct {
			SandboxPolicy struct{ WritableRoots []string }
		}
	}
	readMemoryTrace(t, trace, "turn-start", &req)
	roots := req.Params.SandboxPolicy.WritableRoots
	if memory == "" && len(roots) != 0 || memory != "" && !slices.Contains(roots, memory) {
		t.Errorf("unexpected writable roots %q, expected memory %q", roots, memory)
	}
}

// CheckPrimaryMemory runs the real thread/start path with and without a local index.
func CheckPrimaryMemory(t *testing.T, start func(*testing.T, bool, string) any) {
	for _, off := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "no-local"}[off], func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte("index-marker"), 0600); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(start(t, off, dir))
			if err != nil {
				t.Fatal(err)
			}
			var req struct {
				Params struct{ DeveloperInstructions string }
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Fatal(err)
			}
			text := req.Params.DeveloperInstructions
			if !strings.Contains(text, "memory_remember") || !strings.Contains(text, "Never just say") {
				t.Fatal("missing durable writer")
			}
			for _, want := range []string{"index-marker", dir, "apply_patch", "frontmatter"} {
				if strings.Contains(text, want) == off {
					t.Errorf("wrong local memory guidance for %q", want)
				}
			}
		})
	}
}
