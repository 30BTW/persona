package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"

	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// claude.GlobLiteralLast finds what filepath.Glob finds, in the same order, without reading the directories its last
// element is looked for in (#19447): a file in several project directories, in none, a project "directory" that is a
// file, a linked project directory, a link whose target is gone, and patterns Glob takes as they are.
func TestGlobLiteralLastFindsWhatGlobFinds(t *testing.T) {
	projects := filepath.Join(t.TempDir(), "projects")
	const id = "0bd545f1-681d-4d98-bf5a-000000000001"
	write := func(rel string) {
		p := filepath.Join(projects, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("-work-b/" + id + ".jsonl")
	write("-work-a/" + id + ".jsonl")
	write("-work-a/other.jsonl")
	write("-work-c/other.jsonl")
	write("not-a-dir")
	if err := os.Mkdir(filepath.Join(projects, "-work-empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(projects, "-work-b"), filepath.Join(projects, "-work-linked")); err != nil {
		t.Skipf("symlinks: %v", err)
	}
	if err := os.Symlink(filepath.Join(projects, "gone.jsonl"), filepath.Join(projects, "-work-c", id+".jsonl")); err != nil {
		t.Fatal(err)
	}

	for _, pattern := range []string{
		filepath.Join(projects, "*", id+".jsonl"),
		filepath.Join(projects, "*", "missing.jsonl"),
		filepath.Join(projects, "*", "*.jsonl"),
		filepath.Join(projects, "-work-a", "*.jsonl"),
		filepath.Join(projects, "-work-a", id+".jsonl"),
		filepath.Join(projects, "*"),
		filepath.Join(projects, "*", "-work-a", id+".jsonl"),
	} {
		want, _ := filepath.Glob(pattern)
		if got := claude.GlobLiteralLast(pattern); !slices.Equal(got, want) {
			t.Errorf("claude.GlobLiteralLast(%s) = %v, want %v", pattern, got, want)
		}
	}
	if got := claude.GlobLiteralLast(filepath.Join(projects, "*", id+".jsonl")); len(got) != 4 {
		t.Errorf("found %d copies, want 4 (a, b, linked b, dangling link in c): %v", len(got), got)
	}
}

// BenchmarkTranscriptPathMiss is one look for a transcript no projects directory has (a pi or opencode row, a Claude
// pane before its first line) among the hub machine's 419 project directories and 5,972 transcripts of #19447. Each
// such row looked twice a list pass.
func BenchmarkTranscriptPathMiss(b *testing.B) {
	n, _ := listNode(b)
	for p := range 419 {
		dir := filepath.Join(n.home, ".claude", "projects", "-work-project-"+strconv.Itoa(p))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		count := 5972 / 419 // 14, and one more in the first 5972 % 419 directories: 5,972 in all
		if p < 5972%419 {
			count++
		}
		for i := range count {
			if err := os.WriteFile(filepath.Join(dir, listID(p*20+i)+".jsonl"), []byte("{}\n"), 0o600); err != nil {
				b.Fatal(err)
			}
		}
	}
	id := listID(999_999)
	if p := n.transcriptPath(id); p != "" {
		b.Fatalf("found %s", p)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		n.transcriptPath(id)
	}
}
