package assistantskills

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func writeSkillFile(t testing.TB, path, name, extra string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("---\nname: %s\ndescription: skill %s\n%s---\nBody\n", name, name, extra)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestModelCatalogRejectsSkillFileSymlinkOutsideWorkspace(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	root := filepath.Join(workspace, ".agents", "skills")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}

	outsideFile := filepath.Join(outside, "secret-skill", "SKILL.md")
	writeSkillFile(t, outsideFile, "escaped-skill", "")

	// Legitimate regular skill inside workspace.
	writeSkillFile(t, filepath.Join(root, "valid", "SKILL.md"), "valid", "")

	// Legitimate symlinked SKILL.md pointing to another file inside workspace.
	sharedInside := filepath.Join(workspace, "shared", "SKILL.md")
	writeSkillFile(t, sharedInside, "inside-link", "")
	if err := os.MkdirAll(filepath.Join(root, "inside-link"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sharedInside, filepath.Join(root, "inside-link", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	// Real in-workspace directory whose SKILL.md is an absolute symlink outside workspace.
	if err := os.MkdirAll(filepath.Join(root, "escape-abs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(root, "escape-abs", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	// Real in-workspace directory whose SKILL.md is a relative traversal symlink outside workspace.
	if err := os.MkdirAll(filepath.Join(root, "escape-rel"), 0o700); err != nil {
		t.Fatal(err)
	}
	relTarget, err := filepath.Rel(filepath.Join(root, "escape-rel"), outsideFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(relTarget, filepath.Join(root, "escape-rel", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	// Chained symlink inside workspace that ultimately escapes outside workspace.
	if err := os.MkdirAll(filepath.Join(root, "escape-chain"), 0o700); err != nil {
		t.Fatal(err)
	}
	hop := filepath.Join(workspace, "hop-skill.md")
	if err := os.Symlink(outsideFile, hop); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hop, filepath.Join(root, "escape-chain", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	// Directory symlink escaping workspace.
	if err := os.Symlink(filepath.Join(outside, "secret-skill"), filepath.Join(root, "escape-dir")); err != nil {
		t.Fatal(err)
	}

	entries, err := ModelCatalog(root, workspace)
	if err != nil {
		t.Fatalf("ModelCatalog: %v", err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name)
	}
	want := []string{"inside-link", "valid"}
	if !slices.Equal(got, want) {
		t.Fatalf("ModelCatalog names = %v, want %v", got, want)
	}
}

func TestRapidModelCatalogWorkspaceContainment(t *testing.T) {
	var outsideFileHits, insideFileLinkHits, outsideDirHits int

	rapid.Check(t, func(rt *rapid.T) {
		base := t.TempDir()
		workspace := filepath.Join(base, "ws")
		outside := filepath.Join(base, "out")
		root := filepath.Join(workspace, ".agents", "skills")
		if err := os.MkdirAll(root, 0o700); err != nil {
			rt.Fatal(err)
		}
		realWS, err := filepath.EvalSymlinks(workspace)
		if err != nil {
			rt.Fatal(err)
		}

		outsideDir := filepath.Join(outside, "ext")
		outsideFile := filepath.Join(outsideDir, "SKILL.md")
		writeSkillFile(t, outsideFile, "ext-skill", "")

		insideSharedDir := filepath.Join(workspace, "shared")
		insideSharedFile := filepath.Join(insideSharedDir, "SKILL.md")
		writeSkillFile(t, insideSharedFile, "shared-skill", "")

		n := rapid.IntRange(1, 8).Draw(rt, "entries")
		want := map[string]bool{}
		for i := range n {
			kind := rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("kind_%d", i))
			dirName := fmt.Sprintf("s%d", i)
			if kind == 5 {
				dirName = fmt.Sprintf(".hidden%d", i)
			}
			entryDir := filepath.Join(root, dirName)
			switch kind {
			case 0: // regular in-workspace skill
				writeSkillFile(t, filepath.Join(entryDir, "SKILL.md"), dirName, "")
				want[dirName] = true
			case 1: // in-workspace directory with SKILL.md symlink pointing inside workspace
				insideFileLinkHits++
				if err := os.MkdirAll(entryDir, 0o700); err != nil {
					rt.Fatal(err)
				}
				target := filepath.Join(insideSharedDir, fmt.Sprintf("in_%d.md", i))
				writeSkillFile(t, target, dirName, "")
				if err := os.Symlink(target, filepath.Join(entryDir, "SKILL.md")); err != nil {
					rt.Fatal(err)
				}
				want[dirName] = true
			case 2: // in-workspace directory with SKILL.md symlink escaping outside workspace
				outsideFileHits++
				if err := os.MkdirAll(entryDir, 0o700); err != nil {
					rt.Fatal(err)
				}
				if err := os.Symlink(outsideFile, filepath.Join(entryDir, "SKILL.md")); err != nil {
					rt.Fatal(err)
				}
			case 3: // directory symlink escaping outside workspace
				outsideDirHits++
				if err := os.Symlink(outsideDir, entryDir); err != nil {
					rt.Fatal(err)
				}
			case 4: // in-workspace directory symlink pointing inside workspace
				targetDir := filepath.Join(workspace, "linked", dirName)
				writeSkillFile(t, filepath.Join(targetDir, "SKILL.md"), dirName, "")
				if err := os.Symlink(targetDir, entryDir); err != nil {
					rt.Fatal(err)
				}
				want[dirName] = true
			case 5: // hidden directory
				writeSkillFile(t, filepath.Join(entryDir, "SKILL.md"), dirName, "")
			case 6: // disable-model-invocation: true
				writeSkillFile(t, filepath.Join(entryDir, "SKILL.md"), dirName, "disable-model-invocation: true\n")
			}
		}

		entries, err := ModelCatalog(root, workspace)
		if err != nil {
			rt.Fatalf("ModelCatalog: %v", err)
		}
		got := map[string]bool{}
		for _, e := range entries {
			got[e.Name] = true
			realDir, err := filepath.EvalSymlinks(e.Directory)
			if err != nil {
				rt.Fatalf("returned entry %q dir unreadable: %v", e.Name, err)
			}
			if rel, err := filepath.Rel(realWS, realDir); err != nil || !filepath.IsLocal(rel) {
				rt.Fatalf("returned entry %q dir %q escaped workspace %q", e.Name, realDir, realWS)
			}
			realFile, err := filepath.EvalSymlinks(filepath.Join(e.Directory, "SKILL.md"))
			if err != nil {
				rt.Fatalf("returned entry %q SKILL.md unreadable: %v", e.Name, err)
			}
			if rel, err := filepath.Rel(realWS, realFile); err != nil || !filepath.IsLocal(rel) {
				rt.Fatalf("returned entry %q SKILL.md %q escaped workspace %q", e.Name, realFile, realWS)
			}
		}
		if len(got) != len(want) {
			rt.Fatalf("ModelCatalog names = %v, want %v", got, want)
		}
		for k := range want {
			if !got[k] {
				rt.Fatalf("ModelCatalog missing expected %q (got=%v)", k, got)
			}
		}
	})

	if outsideFileHits == 0 || insideFileLinkHits == 0 || outsideDirHits == 0 {
		t.Fatalf("anti-vacuity: outsideFileHits=%d insideFileLinkHits=%d outsideDirHits=%d",
			outsideFileHits, insideFileLinkHits, outsideDirHits)
	}
}
