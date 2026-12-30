package taskboundary_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEvaluateShellCdWritableRootsControlFlowAndTargetValidation(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	allowedSub := filepath.Join(allowed, "sub")
	outside := filepath.Join(home, "outside")
	outsideAllowed := filepath.Join(outside, "allowed")
	for _, dir := range []string{allowedSub, outsideAllowed} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	allowedFile := filepath.Join(repo, "allowed_file")
	if err := os.WriteFile(allowedFile, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	inRootFile := filepath.Join(allowed, "regular_file")
	if err := os.WriteFile(inRootFile, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}

	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}

	deniedCases := []struct {
		name string
		cwd  string
		cmd  string
	}{
		{"missing_dir_semicolon_rel", repo, "cd allowed/missing; touch ok.txt"},
		{"missing_dir_semicolon_abs", repo, "cd " + filepath.Join(allowed, "missing") + "; touch ok.txt"},
		{"missing_dir_and", repo, "cd allowed/missing && touch ok.txt"},
		{"missing_dir_or", repo, "cd allowed/missing || touch ok.txt"},
		{"missing_dir_dotdot_and", repo, "cd allowed/missing/.. && touch ok.txt"},
		{"file_target_semicolon", repo, "cd allowed_file; touch ok.txt"},
		{"file_target_and", repo, "cd allowed_file && touch ok.txt"},
		{"in_root_file_target_semicolon", repo, "cd allowed/regular_file; touch ok.txt"},
		{"in_root_file_dotdot_semicolon", repo, "cd allowed/regular_file/..; touch ok.txt"},
		{"in_root_file_dotdot_and", repo, "cd allowed/regular_file/.. && touch ok.txt"},
		{"existing_dir_semicolon", repo, "cd allowed; touch ok.txt"},
		{"existing_dir_newline", repo, "cd allowed\ntouch ok.txt"},
		{"existing_dir_pipe", repo, "cd allowed | touch ok.txt"},
		{"existing_dir_pipe_all", repo, "cd allowed |& touch ok.txt"},
		{"existing_dir_background", repo, "cd allowed & touch ok.txt"},
		{"existing_dir_or", repo, "cd allowed || touch ok.txt"},
		{"subshell_semicolon", repo, "(cd allowed); touch ok.txt"},
		{"subshell_and", repo, "(cd allowed) && touch ok.txt"},
		{"block_semicolon", repo, "{ cd allowed; }; touch ok.txt"},
		{"negated_cd_and", repo, "! cd allowed && touch ok.txt"},
		{"negated_missing_cd_and", repo, "! cd allowed/missing && touch ok.txt"},
		{"or_true_and_shortcircuit", repo, "cd allowed || true && touch ok.txt"},
		{"pipe_tail_cd_and", repo, "echo hi | cd allowed && touch ok.txt"},
		{"pipe_tail_cd_outside_from_allowed", allowed, "echo hi | cd " + outside + " && touch pwn.txt"},
		{"redir_on_cd_before_chdir", repo, "cd allowed > ok.txt"},
		{"input_redir_semicolon", repo, "cd allowed < /nonexistent; touch ok.txt"},
		{"input_redir_or", repo, "cd allowed < /nonexistent || touch ok.txt"},
		{"cdpath_prefix_assign", repo, "CDPATH=" + outside + " cd allowed && touch pwn.txt"},
		{"cdpath_stmt_assign", repo, "CDPATH=" + outside + "; cd allowed && touch pwn.txt"},
		{"external_cd_binary", repo, "/usr/bin/cd allowed && touch ok.txt"},
		{"cd_tilde_rejected", repo, "cd ~ && touch ok.txt"},
		{"cd_back_out_of_root", repo, "cd allowed && cd .. && touch pwn.txt"},
		{"cd_and_background_trailing_write", repo, "cd allowed && touch ok.txt & touch escape.txt"},
		{"chained_cd_then_or_write", repo, "cd allowed && cd sub || touch ok.txt"},
	}

	for _, tc := range deniedCases {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			dec := taskboundary.Evaluate(bc, home, repo, tc.cwd, "Bash", "", mustJSON(t, map[string]any{"command": tc.cmd}), nil, nil)
			if !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("Bash(%q) from cwd=%q: got denied=%v code=%q, want denied/writable_roots", tc.cmd, tc.cwd, dec.Denied(), dec.Code())
			}
		})
	}

	allowedCases := []struct {
		name string
		cwd  string
		cmd  string
	}{
		{"abs_existing_and_touch", repo, "cd " + allowed + " && touch ok.txt"},
		{"rel_existing_and_touch", repo, "cd allowed && touch ok.txt"},
		{"dotrel_existing_and_touch", repo, "cd ./allowed && touch ok.txt"},
		{"existing_and_redir", repo, "cd " + allowed + " && echo hi > ok.txt"},
		{"chained_existing_sub_and_touch", repo, "cd " + allowed + " && cd sub && touch ok.txt"},
		{"sub_dotdot_still_inside_allowed", repo, "cd " + allowedSub + " && cd .. && touch ok.txt"},
		{"existing_and_pipeline_tee", repo, "cd " + allowed + " && echo hi | tee ok.txt"},
		{"existing_devnull_redir_and_touch", repo, "cd " + allowed + " 2>/dev/null && touch ok.txt"},
		{"semicolon_with_abs_in_root_target", repo, "cd " + allowed + "; touch " + filepath.Join(allowed, "ok.txt")},
		{"semicolon_when_both_cwds_inside_root", allowed, "cd sub; touch ok.txt"},
		{"background_confined_write", repo, "cd " + allowed + " && touch ok.txt &"},
	}

	for _, tc := range allowedCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			dec := taskboundary.Evaluate(bc, home, repo, tc.cwd, "Bash", "", mustJSON(t, map[string]any{"command": tc.cmd}), nil, nil)
			if dec.Denied() {
				t.Fatalf("safe Bash(%q) from cwd=%q unexpectedly denied: %s", tc.cmd, tc.cwd, dec.Reason())
			}
		})
	}
}

func TestEvaluateShellCdSymlinkTargets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	allowedSub := filepath.Join(allowed, "sub")
	outside := filepath.Join(home, "outside")
	for _, dir := range []string{allowedSub, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	linkToAllowed := filepath.Join(home, "allowed-link")
	if err := os.Symlink(allowed, linkToAllowed); err != nil {
		t.Fatal(err)
	}
	outsideLinkToSub := filepath.Join(repo, "outside-link-to-sub")
	if err := os.Symlink(allowedSub, outsideLinkToSub); err != nil {
		t.Fatal(err)
	}
	escapeDirLink := filepath.Join(allowed, "escape-dir")
	if err := os.Symlink(outside, escapeDirLink); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(allowed, "dangling-dir")
	if err := os.Symlink(filepath.Join(outside, "missing"), danglingLink); err != nil {
		t.Fatal(err)
	}

	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}

	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"symlink_to_outside_dir", "cd " + escapeDirLink + " && touch pwn.txt"},
		{"symlink_to_outside_dir_dotdot", "cd " + escapeDirLink + "/.. && touch pwn.txt"},
		{"dangling_symlink_target", "cd " + danglingLink + " && touch pwn.txt"},
		{"logical_vs_physical_dotdot_mismatch", "cd " + outsideLinkToSub + "/.. && touch pwn.txt"},
	} {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", mustJSON(t, map[string]any{"command": tc.cmd}), nil, nil)
			if !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("Bash(%q): got denied=%v code=%q, want denied/writable_roots", tc.cmd, dec.Denied(), dec.Code())
			}
		})
	}

	// Direct symlink to an existing allowed directory without .. disagreement stays allowed.
	cmd := "cd " + linkToAllowed + " && touch ok.txt"
	if dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil); dec.Denied() {
		t.Fatalf("safe symlink cd %q unexpectedly denied: %s", cmd, dec.Reason())
	}
}
