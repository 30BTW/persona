package writeboundary

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fixture struct {
	home, assistant, memory, extra, repo string
}

func setup(t *testing.T) fixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the boundary filesystem policy supports Darwin and Linux")
	}
	home := t.TempDir()
	f := fixture{
		home: home, assistant: filepath.Join(home, ".persona", "assistant"),
		memory: filepath.Join(home, ".persona", "conversation", "memory"),
		extra:  filepath.Join(home, "extra"), repo: filepath.Join(home, "code", "project"),
	}
	for _, dir := range []string{f.assistant, f.memory, f.extra, f.repo} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, dest := range map[string]string{
		filepath.Join(f.assistant, "outside"):  f.repo,
		filepath.Join(f.assistant, "dangling"): filepath.Join(f.repo, "new-parent", "file"),
		filepath.Join(f.assistant, "loop"):     "loop",
		filepath.Join(f.extra, "notes.md"):     filepath.Join(f.repo, "notes.md"),
		filepath.Join(f.home, "alias"):         f.assistant,
	} {
		if err := os.Symlink(dest, link); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(f.repo, "hardlink-target")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(f.assistant, "hardlink")); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) boundary(mode string) Boundary {
	return New(mode, f.home, []string{"~/.persona/assistant", f.memory, f.extra})
}

func TestShellBoundary(t *testing.T) {
	f := setup(t)
	allowed := []string{
		"git status", "git status --short", "git --no-pager log -n 5", "git diff",
		"git show HEAD", "git branch --list", "git branch -a", "git rev-parse --show-toplevel",
		"git ls-files", "git blame -- file", "git merge-base a b", "git describe", "git tag -l",
		"git -C " + f.repo + " status", "git worktree list", "gh pr view",
		"cd " + f.repo + " && git status", "git log -n 5 | head -n 3",
		"rg -n 'git push' .", "sed -n '1,3p' README.md", "find . -type f -print",
		"echo 'git clone' >/dev/null", "echo x 2>&1", "echo x >&-",
		"echo x > ~/.persona/assistant/notes.md",
		"echo x > \"$HOME/.persona/assistant/notes.md\"",
		"DEST=\"" + f.memory + "/Daily Notes.md\"; echo x > \"$DEST\"",
		"echo x | tee " + f.assistant + "/notes.md",
		"cat <<'EOF' > " + f.assistant + "/notes.md\n$(git commit -m literal)\nEOF",
		"cd " + f.assistant + " && echo x > notes.md",
		"cp " + f.repo + "/input.md " + f.assistant + "/copy.md",
		"mv " + f.assistant + "/copy.md " + f.memory + "/moved.md",
		"rm " + f.assistant + "/notes.md",
		"sed -i '' 's/a/b/g' " + f.assistant + "/notes.md",
		"sh -c 'git status'",
		"eval 'git status'",
		"git diff --text",
		"git grep --text foo",
		"git show --text HEAD",
		"git log -p --text",
		"rg --pretty pattern .",
		"rg -- --pre notes.txt",
		"grep -- --pre notes.txt",
		"rg -e --pre notes.txt",
		"tree -L 2",
		"tree -L2",
		"tree -a -L 2 -I node_modules",
		"tree -P '*.go' .",
		"sort -t: -k2,2n file.txt",
		"sort -t , -k 2 file.txt",
		"sort -rnk2,2 file.txt",
		"cp -r " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"cp -R " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"cp -a " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"cp -p " + f.repo + "/input.md " + f.assistant + "/copy.md",
		"cp --recursive " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"cp --archive " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"env -u http_proxy -u https_proxy gh pr view 123",
		"env -uFOO git status",
		"env --unset http_proxy --unset=https_proxy git log -n 5",
		"uniq -D file.txt",
		"uniq -f 1 -s 2 -w 5 file.txt",
		"uniq -f1 -s2 -w5 file.txt",
		"uniq --skip-fields=1 --skip-chars 2 --check-chars=5 --all-repeated=separate file.txt",
		"date -I",
		"date -Is",
		"date --iso-8601=seconds",
		"date --universal",
		"date --rfc-3339=seconds",
		"date --rfc-3339 date",
		"sha1sum file.txt",
		"sha512sum file.txt",
		"cksum file.txt",
		"md5 file.txt",
		"paste a.txt b.txt",
		"hexdump -C file.bin",
		"od -tx1 file.bin",
		"nproc",
		"whereis git",
	}
	for _, command := range allowed {
		t.Run("allow/"+command, func(t *testing.T) {
			if got := f.boundary(ModeEnforce).CheckCommand(f.repo, command); got.Action() != Pass {
				t.Errorf("got %+v", got)
			}
		})
	}
	refused := []string{
		"git clone https://example.com/repo.git",
		"git rebase origin/dev && git push -f",
		"sh -c 'git commit -m x'",
		"eval 'git fetch origin'",
		"git status; git clean -fd",
		"git status | git push",
		"echo $(git checkout main)",
		"cat <(git reset --hard)",
		"echo x > " + f.repo + "/file.cc",
		"echo x >> " + f.repo + "/file.cc",
		"echo x >| " + f.repo + "/file.cc",
		"echo x <> " + f.repo + "/file.cc",
		"echo x &>> " + f.repo + "/file.cc",
		"echo x >& " + f.repo + "/file.cc",
		"echo x > " + f.assistant + "/outside/new.cc",
		"echo x > " + f.assistant + "/dangling",
		"echo x > " + f.assistant + "/loop",
		"echo x > " + f.assistant + "/hardlink",
		"echo x > " + f.assistant + "/outside/../file.cc",
		"echo x > " + f.assistant + "/does-not-exist/../file.cc",
		"echo x | tee " + f.assistant + "/allowed " + f.repo + "/file.cc",
		"W=git; S=push; \"$W\" \"$S\"",
		"DEST=" + f.repo + "/file.cc; echo x > \"$DEST\"",
		"echo x > \"$DEST\"",
		"HOME=" + f.repo + "; echo x > ~/notes.md",
		"cd " + f.repo + " && echo x > notes.md",
		"cd " + f.repo + "; echo x > notes.md",
		"echo x > '~/.persona/assistant/notes.md'",
		"git diff --output=" + f.repo + "/file.cc",
		"git diff --out=" + f.repo + "/file.cc",
		"git diff --textconv HEAD",
		"git diff --textc HEAD",
		"git -c core.fsmonitor=/path/to/program status",
		"git branch -D work",
		"git branch -m current next",
		"git tag version",
		"git worktree remove some-worktree",
		"git stash push",
		"gh pr edit 1 --title test",
		"gh pr view --web",
		"cp " + f.repo + "/notes.md " + f.extra,
		"cp -r " + f.repo + "/dir " + f.repo + "/copy-dir",
		"cp -r " + f.repo + "/dir " + f.assistant + "/outside",
		"cp -r " + f.repo + "/outside " + f.assistant,
		"cp -r " + f.repo + "/dir/. " + f.assistant,
		"cp -r " + f.repo + "/dir/ " + f.extra,
		"cp -t " + f.assistant + " " + f.repo + "/notes.md",
		"env -u",
		"env -u http_proxy git push",
		"env -u HOME sh -c 'echo x > ~/notes.md'",
		"env --unset=bad-name git status",
		"uniq -f 1 input.txt " + f.repo + "/out.txt",
		"uniq -f",
		"uniq --skip-fields",
		"date -s '2026-01-01'",
		"date -Ibad",
		"date --iso-8601=bad",
		"date --rfc-3339 invalid",
		"mv " + f.repo + "/notes.md " + f.assistant,
		"rm -rf " + f.repo,
		"sed -i 's/a/b/g' " + f.repo + "/notes.md",
		"sed -n '1w " + f.repo + "/notes.md' input",
		`find . -exec git commit -m x \;`,
		"find . -fprint " + f.repo + "/notes.md",
		"sort -bo/path input",
		"sort -o " + f.repo + "/out.txt input",
		"sort -t: -k2,2n -o " + f.repo + "/out.txt input",
		"sort --output=" + f.repo + "/out.txt input",
		"sort -k",
		"tree -o " + f.repo + "/out.txt",
		"tree -L 2 -o " + f.repo + "/out.txt",
		"tree -L",
		"uniq -- input -file",
		"rg --pre=program pattern file",
		"rg --pre program pattern file",
		"rg --pre-glob '*.pdf' pattern file",
		"rg -e foo --pre=cmd file",
		"rg --engine=pcre2 pattern file",
		"cat <<EOF > " + f.assistant + "/notes.md\n$(git commit -m x)\nEOF",
		"python3 -c 'pass'",
		"echo 'unterminated",
	}
	for _, command := range refused {
		t.Run("refuse/"+command, func(t *testing.T) {
			deny := f.boundary(ModeEnforce).CheckCommand(f.repo, command)
			if deny.Action() != Deny || deny.Target() == "" || !strings.Contains(deny.Reason(), "agent_send") || !strings.Contains(deny.Reason(), "task_plan") {
				t.Errorf("enforce got %+v", deny)
			}
			confirm := f.boundary(ModeConfirm).CheckCommand(f.repo, command)
			if confirm.Action() != Confirm || !strings.Contains(confirm.Reason(), "task_plan") {
				t.Errorf("confirm got %+v", confirm)
			}
			if got := f.boundary(ModeOff).CheckCommand(f.repo, command); got != (Decision{}) {
				t.Errorf("off got %+v", got)
			}
		})
	}
}

func TestNativeWriteToolsAndCanonicalRoots(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)
	cases := []struct {
		tool, cwd string
		input     any
		want      Action
	}{
		{"Edit", f.repo, map[string]string{"file_path": f.assistant + "/notes.md"}, Allow},
		{"Write", f.repo, map[string]string{"file_path": "~/.persona/assistant/notes.md"}, Allow},
		{"MultiEdit", f.memory, map[string]any{"file_path": "notes.md", "edits": []map[string]string{{"old_string": "a", "new_string": "b"}}}, Allow},
		{"MultiEdit", f.memory, map[string]any{"files": []map[string]string{{"path": "notes.md"}, {"path": f.repo + "/README.md"}}}, Deny},
		{"NotebookEdit", f.extra, map[string]string{"notebook_path": "new.ipynb"}, Allow},
		{"write_file", f.repo, map[string]string{"AbsolutePath": f.assistant + "/new.md"}, Allow},
		{"edit_file", f.repo, map[string]string{"path": "a.cc"}, Deny},
		{"Edit", f.repo, map[string]string{"path": f.assistant + "/outside/new.md"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/dangling"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/loop"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/hardlink"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/outside/../new.md"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.home + "/alias/notes.md"}, Allow},
		{"Write", f.repo, map[string]string{"path": " " + f.assistant + "/notes.md"}, Deny},
		{"Write", f.repo, map[string]string{}, Deny},
		{"run_command", f.repo, map[string]string{"command": "git push"}, Deny},
		{"run_command", f.repo, map[string]string{"cmd": "git status"}, Pass},
		{"run_command", f.repo, map[string]string{"command": "git status", "cmd": "git push"}, Deny},
		{"mcp__lark__larkx_send", f.repo, map[string]string{"path": f.repo + "/notes.md"}, Pass},
		{"larkx_send", f.repo, map[string]string{"path": f.repo + "/notes.md"}, Pass},
		{"Read", f.repo, map[string]string{"file_path": "a.cc"}, Pass},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.input)
		if err != nil {
			t.Fatal(err)
		}
		if got := b.CheckTool(tc.tool, tc.cwd, raw); got.Action() != tc.want {
			t.Errorf("%s %s: got %+v, want action %v", tc.tool, raw, got, tc.want)
		}
	}
	roots := CanonicalRoots(f.home, []string{"~/alias", f.assistant, "/", f.assistant + "/loop", f.extra + "/pending"})
	if len(roots) != 2 || roots[0] == roots[1] || filepath.Base(roots[0]) != "assistant" || filepath.Base(roots[1]) != "pending" {
		t.Errorf("canonical roots: %v", roots)
	}
	if got := b.CheckPaths(f.memory, []string{"index.md", "../outside.md"}); got.Action() != Deny {
		t.Errorf("Codex multi-path check got %+v", got)
	}
	if got := (Boundary{}).CheckTool("Edit", f.repo, []byte("{broken JSON")); got != (Decision{}) {
		t.Errorf("zero boundary evaluated tool input: %+v", got)
	}
}

func TestPowerShellBoundaryAllowsPlainReadsAndStopsWrites(t *testing.T) {
	check := func(mode, command string) Decision {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return New(mode, "", nil).CheckTool("PowerShell", "", raw)
	}
	for _, command := range []string{"git status", "git.exe log -n 5", "gh pr view", "Get-Content C:\\docs\\notes.md"} {
		if result := check(ModeEnforce, command); result.Action() != Pass {
			t.Fatalf("read %q: %v", command, result.Reason())
		}
	}
	for _, command := range []string{"git clone https://example.com/repo.git", "Set-Content C:\\code\\file.cs x", "git status; git push"} {
		if result := check(ModeEnforce, command); result.Action() != Deny || !strings.Contains(result.Reason(), "task_plan") {
			t.Fatalf("write %q: %+v", command, result)
		}
		if result := check(ModeConfirm, command); result.Action() != Confirm {
			t.Fatalf("confirmed write %q: %+v", command, result)
		}
		if result := check(ModeOff, command); result.Action() != Pass {
			t.Fatalf("disabled policy changed %q: %+v", command, result)
		}
	}
}

func TestRecursiveCopyDestinationTreeHardlink(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	cleanDir := filepath.Join(f.memory, "clean-dest")
	if err := os.MkdirAll(cleanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanDir, "normal.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}

	hardlinkDir := filepath.Join(f.memory, "hardlink-dest")
	if err := os.MkdirAll(hardlinkDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(f.repo, "hardlink-target"), filepath.Join(hardlinkDir, "linked.txt")); err != nil {
		t.Fatal(err)
	}

	if got := b.CheckCommand(f.repo, "cp -r "+f.repo+"/dir/. "+cleanDir); got.Action() != Pass {
		t.Fatalf("clean existing destination tree should pass, got %+v", got)
	}
	for _, cmd := range []string{
		"cp -r " + f.repo + "/dir/. " + hardlinkDir,
		"cp -a " + f.repo + "/dir/ " + hardlinkDir,
	} {
		if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
			t.Errorf("%q should be denied when destination tree contains hardlinked file, got %+v", cmd, got)
		}
	}
}
