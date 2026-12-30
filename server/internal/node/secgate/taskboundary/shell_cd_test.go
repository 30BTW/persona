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
	if runtime.GOOS == "windows" {
		t.Skip("POSIX writable-root test")
	}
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
	allowedDeep := filepath.Join(allowedSub, "deep")
	dir1 := filepath.Join(repo, "dir1")
	dir2 := filepath.Join(repo, "dir2")
	outside := filepath.Join(home, "outside")
	for _, dir := range []string{allowedDeep, dir1, dir2, outside} {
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
	outsideLinkToDeep := filepath.Join(repo, "outside-link-to-deep")
	if err := os.Symlink(allowedDeep, outsideLinkToDeep); err != nil {
		t.Fatal(err)
	}
	hopToOutsideLink := filepath.Join(repo, "hop-to-outside-link")
	if err := os.Symlink(outsideLinkToSub, hopToOutsideLink); err != nil {
		t.Fatal(err)
	}
	dir1ToDir2 := filepath.Join(dir1, "to-dir2")
	if err := os.Symlink(dir2, dir1ToDir2); err != nil {
		t.Fatal(err)
	}
	dir2ToSub := filepath.Join(dir2, "to-sub")
	if err := os.Symlink(allowedSub, dir2ToSub); err != nil {
		t.Fatal(err)
	}
	inRootDeepLink := filepath.Join(allowed, "deep-link")
	if err := os.Symlink(allowedDeep, inRootDeepLink); err != nil {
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
		cwd  string
		cmd  string
	}{
		{"symlink_to_outside_dir", repo, "cd " + escapeDirLink + " && touch pwn.txt"},
		{"symlink_to_outside_dir_dotdot", repo, "cd " + escapeDirLink + "/.. && touch pwn.txt"},
		{"dangling_symlink_target", repo, "cd " + danglingLink + " && touch pwn.txt"},
		{"logical_vs_physical_dotdot_mismatch", repo, "cd " + outsideLinkToSub + "/.. && touch pwn.txt"},
		{"symlink_to_sub_then_cd_dotdot", repo, "cd outside-link-to-sub && cd .. && touch pwn.txt"},
		{"symlink_to_sub_dot_then_cd_dotdot", repo, "cd outside-link-to-sub && cd . && cd .. && touch pwn.txt"},
		{"abs_symlink_to_sub_then_cd_dotdot", repo, "cd " + outsideLinkToSub + " && cd .. && touch pwn.txt"},
		{"symlink_to_sub_into_deep_then_two_dotdots", repo, "cd outside-link-to-sub && cd deep && cd .. && cd .. && touch pwn.txt"},
		{"symlink_to_sub_into_deep_then_double_dotdot", repo, "cd outside-link-to-sub && cd deep && cd ../.. && touch pwn.txt"},
		{"two_hop_symlink_then_cd_dotdot", repo, "cd hop-to-outside-link && cd .. && touch pwn.txt"},
		{"chained_symlink_hops_then_cd_dotdot", repo, "cd dir1/to-dir2 && cd to-sub && cd .. && touch pwn.txt"},
		{"or_branch_merges_symlink_logical_pwd", repo, "cd allowed/sub || cd outside-link-to-sub && cd .. && touch pwn.txt"},
		{"start_cwd_is_symlink_then_cd_dotdot", outsideLinkToSub, "cd .. && touch pwn.txt"},
		{"start_cwd_is_symlink_into_deep_then_two_dotdots", outsideLinkToSub, "cd deep && cd .. && cd .. && touch pwn.txt"},
		{"in_root_deep_symlink_then_cd_dotdot", repo, "cd allowed/deep-link && cd .. && touch ok.txt"},
		{"symlink_to_deep_then_double_dotdot", repo, "cd outside-link-to-deep && cd ../.. && touch pwn.txt"},
	} {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			dec := taskboundary.Evaluate(bc, home, repo, tc.cwd, "Bash", "", mustJSON(t, map[string]any{"command": tc.cmd}), nil, nil)
			if !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("Bash(%q) from cwd=%q: got denied=%v code=%q, want denied/writable_roots", tc.cmd, tc.cwd, dec.Denied(), dec.Code())
			}
		})
	}

	for _, tc := range []struct {
		name string
		cwd  string
		cmd  string
	}{
		{"direct_symlink_to_allowed", repo, "cd " + linkToAllowed + " && touch ok.txt"},
		{"direct_symlink_to_sub", repo, "cd outside-link-to-sub && touch ok.txt"},
		{"real_multilevel_cd_sub_then_dotdot", repo, "cd allowed/sub && cd .. && touch ok.txt"},
		{"real_multilevel_cd_deep_then_double_dotdot", repo, "cd allowed/sub/deep && cd ../.. && touch ok.txt"},
		{"real_separate_cd_sub_deep_then_dotdots", repo, "cd allowed && cd sub && cd deep && cd .. && cd .. && touch ok.txt"},
		{"symlink_entry_then_real_child_and_back", repo, "cd outside-link-to-sub && cd deep && cd .. && touch ok.txt"},
	} {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			dec := taskboundary.Evaluate(bc, home, repo, tc.cwd, "Bash", "", mustJSON(t, map[string]any{"command": tc.cmd}), nil, nil)
			if dec.Denied() {
				t.Fatalf("safe Bash(%q) from cwd=%q unexpectedly denied: %s", tc.cmd, tc.cwd, dec.Reason())
			}
		})
	}
}
