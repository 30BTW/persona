package machineops

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func BenchmarkOffLimitsWorkDir(b *testing.B) {
	home := b.TempDir()
	state := filepath.Join(home, ".persona")
	work := filepath.Join(b.TempDir(), "persona-work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		b.Fatal(err)
	}
	b.Setenv(identity.WorkDirEnv, work)

	var wr WorkRoots
	// Warm the sync.Once cache before timing the hot path.
	if _, err := wr.Dir(home, state); err != nil {
		b.Fatal(err)
	}
	secretPath := foldPath(filepath.Join(work, "repos", "repo1.git", "config"))
	normalPath := foldPath(filepath.Join(home, "projects", "app", "main.go"))

	b.Run("secret_path", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rels, failed := wr.InWorkDirs(secretPath, home, state)
			if failed || !slices.ContainsFunc(rels, WorkSecret) {
				b.Fatal("expected secret match")
			}
		}
	})
	b.Run("normal_path", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rels, failed := wr.InWorkDirs(normalPath, home, state)
			if failed || slices.ContainsFunc(rels, WorkSecret) {
				b.Fatal("unexpected secret match")
			}
		}
	})
	b.Run("state_and_work_dirs", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if len(wr.StateAndWorkDirs(home, state)) < 3 {
				b.Fatal("expected configured work root")
			}
		}
	})
}
