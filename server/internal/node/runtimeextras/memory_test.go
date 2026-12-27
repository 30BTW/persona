package runtimeextras

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestStandingMemorySurvivesCompactionAndRevocation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte("private-index-entry"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"first", "/compact", "continue"} {
		told, rule, first := RuntimeMemory(dir, true)
		if first != "" || told == nil || *told != dir || !strings.Contains(rule, dir) ||
			!strings.Contains(rule, "MEMORY.md") || strings.Contains(rule, "private-index-entry") {
			t.Fatalf("expected a separate local memory layer: %v, %q", told, rule)
		}
		if text == "first" {
			start := map[string]any{}
			CopyStartMemory(start, agentexec.SendRequest{MemoryDir: told, MemoryRules: rule})
			if start["memory_dir"] != dir || start["memory_instructions"] != rule {
				t.Fatalf("start lost memory: %v", start)
			}
			gates := []prompts.RuntimeGate{{Title: "Example", Command: "example", Tool: "example_tool"}}
			got := FirstTurnInstructions(prompts.RuntimeInstructions{Dir: first, Gates: gates})
			if !strings.Contains(got, "example_tool") || strings.Contains(got, "MEMORY.md") {
				t.Fatalf("first snapshot must contain gates only: %s", got)
			}
		}
	}
	if told, rule, first := RuntimeMemory("", true); told == nil || *told != "" || rule != "" || first != "" {
		t.Fatalf("expected explicit revocation: %v, %q, %q", told, rule, first)
	}
	if told, rule, first := RuntimeMemory("", false); told != nil || rule != "" || first != "" {
		t.Fatalf("unexpected memory in isolated session: %v, %q, %q", told, rule, first)
	}
	told, rule, first := RuntimeMemory(dir, false)
	if told == nil || *told != dir || rule != "" ||
		!strings.Contains(FirstTurnInstructions(prompts.RuntimeInstructions{Dir: first}), "private-index-entry") {
		t.Fatal("legacy runtime lost its first-turn index")
	}
}

func TestFirstTurnInstructionsPreservesUTF8AtTruncationBoundary(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "3-byte rune crossing 24KiB",
			body: strings.Repeat("a", 24*1024-1) + "中tail",
		},
		{
			name: "4-byte rune crossing 24KiB",
			body: strings.Repeat("a", 24*1024-2) + "🚀tail",
		},
		{
			name: "all multibyte runes exceeding 24KiB",
			body: strings.Repeat("中", 9000),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			got := FirstTurnInstructions(prompts.RuntimeInstructions{Dir: dir})
			if !utf8.ValidString(got) {
				t.Fatalf("FirstTurnInstructions emitted invalid UTF-8 for %s", tc.name)
			}
		})
	}
}
