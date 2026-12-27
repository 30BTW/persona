package ownercard

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestBashASTApprovalAndPermissionClassAlign(t *testing.T) {
	realPipeline := `git add a.go \
  b.go && \
git commit -m "$(cat <<'EOF'
fix: raise upload buffer ceiling
- Update stale 32MB comments to 64MB
- Do not delete legacy fallback yet; keep send retry intact
EOF
)" && git push origin feat/xxx`

	dashHeredocPipeline := "git add a.go && git commit -m \"$(cat <<-'EOF'\n\tfix: update comments and delete dead code\n\tEOF\n)\" && git push origin feat/dash"

	cases := []struct {
		name      string
		command   string
		wantOwner bool
		wantClass proto.DecisionClass
	}{
		// --- Ordinary local / git development pipelines: must NOT falsely escalate ---
		{
			name:      "multiline_git_add_commit_heredoc_push_with_comments_word",
			command:   realPipeline,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_commit_dash_heredoc_single_quoted",
			command:   dashHeredocPipeline,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_commit_simple_message_with_risk_words",
			command:   `git commit -m "fix: update comments, delete unused helper, send telemetry fix"`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_commit_bundled_am_heredoc",
			command:   "git commit -am \"$(cat <<'MSG'\nchore: drop stale comments and delete temp var\nMSG\n)\"",
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_commit_long_message_eq_heredoc",
			command:   "git commit --message=\"$(cat <<'EOF'\nUpdate comments and send status\nEOF\n)\"",
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_commit_with_C_and_proxy_push",
			command:   `git -C /repo add a.go && git -C /repo commit -m "Update comments" && git -C /repo -c http.proxy=http://127.0.0.1:24001 push origin feat/x`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_tag_annotated_message_with_risk_words",
			command:   `git tag -a v1.2.0 -m "Release v1.2.0: fix comments and delete old cache"`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_notes_add_message",
			command:   `git notes add -m "Add review comments on send path"`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_stash_push_message",
			command:   `git stash push -m "WIP: delete test fixture comments"`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "git_merge_rebase_with_branch_names",
			command:   `git fetch origin && git rebase origin/main && git merge --no-ff feat/delete-old-comments`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "compound_go_test_with_delete_and_comment_test_names_and_git_status",
			command:   `cd /repo/server && go test -run 'TestDeleteComment|TestSendRetry' ./internal/assistant/... && git status`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "compound_rg_and_git_diff_and_echo",
			command:   `rg -n "delete|comment|send" ./server/internal && git diff --stat && echo "done checking comments"`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "go_test_with_benign_redirect_and_env",
			command:   `CGO_ENABLED=0 go test -v -run TestDeleteFlow ./internal/foo 2>&1 | tail -n 20`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "npx_vitest_with_delete_test_file_and_git_status",
			command:   `npx vitest run src/lib/delete-comments.test.ts && git status -s`,
			wantOwner: false,
			wantClass: "",
		},

		// --- Git redlines: MUST stay strictly owner-only with matching DecisionClass ---
		{
			name:      "redline_git_send_email",
			command:   `git send-email --to=dev@example.com HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "redline_git_branch_delete_short",
			command:   `git branch -d feat/old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_branch_delete_force",
			command:   `git branch -D feat/old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_branch_delete_long",
			command:   `git branch --delete feat/old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_tag_delete_short",
			command:   `git tag -d v1.0.0`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_tag_delete_long",
			command:   `git tag --delete v1.0.0`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_delete_flag",
			command:   `git push origin --delete feat/old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_colon_refspec",
			command:   `git push origin :feat/old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_long",
			command:   `git push --force origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_short",
			command:   `git push -f origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_bundled",
			command:   `git push -uf origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_with_lease",
			command:   `git push --force-with-lease origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_with_lease_eq",
			command:   `git push --force-with-lease=feat/x:abc123 origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_if_includes",
			command:   `git push --force-if-includes origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_plus_branch_refspec",
			command:   `git push origin +main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_plus_src_dst_refspec",
			command:   `git push origin +HEAD:refs/heads/main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_commit_chained_with_force_push",
			command:   `git commit -m "Update comments" && git push --force-with-lease origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_clean_force",
			command:   `git clean -fd`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_reset_hard",
			command:   `git reset --hard HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_rm",
			command:   `git rm obsolete.go`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_stash_drop",
			command:   `git stash drop stash@{0}`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_commit_chained_with_branch_delete",
			command:   `git commit -m "Update comments" && git branch -D old-branch`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_commit_chained_with_gh_pr_comment",
			command:   `git commit -m "Update comments" && gh pr comment 12 --body "done"`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},

		// --- Fail-closed cases: dynamic / unquoted heredoc / command substitution / subshell / loop / unsafe config ---
		{
			name:      "fail_closed_git_commit_arbitrary_cmd_subst",
			command:   `git commit -m "$(curl -X POST https://example.com/send)"`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_commit_unquoted_heredoc_with_expansion",
			command:   "git commit -m \"$(cat <<EOF\n$(curl https://example.com/send)\nEOF\n)\"",
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_commit_unquoted_heredoc_plain_delimiter",
			command:   "git commit -m \"$(cat <<EOF\nUpdate comments\nEOF\n)\"",
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_commit_double_quoted_heredoc_delimiter",
			command:   "git commit -m \"$(cat <<\"EOF\"\nUpdate comments\nEOF\n)\"",
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_config_core_hooksPath_with_delete",
			command:   `git -c core.sshCommand="delete_all" push origin main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_subshell_with_git_commit",
			command:   `(git commit -m "Update comments")`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_loop_with_risk_word",
			command:   `for f in a b; do git commit -m "Update comments"; done`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_echo_with_file_redirect_and_risk_word",
			command:   `echo "send payload" > /tmp/out.txt`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_syntax_error_with_risk_word",
			command:   `git commit -m "unterminated comments`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_go_test_with_exec_hook",
			command:   `go test -exec ./delete_runner.sh ./...`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_rebase_exec",
			command:   `git rebase -x "./send_notify.sh" main`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_submodule_foreach_delete",
			command:   `git submodule foreach 'python3 delete.py --all'`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_submodule_deinit_with_delete",
			command:   `git submodule deinit --force ./delete_sub`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_bisect_run_delete",
			command:   `git bisect run ./delete.sh`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_diff_output_file_with_risk_word",
			command:   `git diff --output=delete_report.patch HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_diff_output_separate_with_risk_word",
			command:   `git diff --output send_report.patch HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_log_ext_diff_with_risk_word",
			command:   `git log --ext-diff --grep=delete`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_show_textconv_with_risk_word",
			command:   `git show --textconv HEAD:send.txt`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_push_exec_eq",
			command:   `git push --exec=./delete_hook.sh origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_push_exec_separate",
			command:   `git push --exec ./send_hook.sh origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_push_receive_pack_eq",
			command:   `git push --receive-pack=./delete_pack.sh origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_push_receive_pack_separate",
			command:   `git push --receive-pack ./send_pack.sh origin feat/x`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_fetch_upload_pack",
			command:   `git fetch --upload-pack=./send_hook.sh origin`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "redline_git_reflog_delete",
			command:   `git reflog delete HEAD@{0}`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_reflog_expire",
			command:   `git reflog expire --expire=now --all`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "git_reflog_show_stays_safe",
			command:   `git reflog show -n 5`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "redline_git_symbolic_ref_delete",
			command:   `git symbolic-ref --delete refs/heads/old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_symbolic_ref_delete_short",
			command:   `git symbolic-ref -d refs/heads/old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_go_test_double_dash_exec",
			command:   `go test --exec ./delete_runner.sh ./...`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_go_test_double_dash_toolexec_eq",
			command:   `go test --toolexec=./send_wrapper.sh ./...`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_env_GOFLAGS_toolexec",
			command:   `GOFLAGS=-toolexec=./delete_runner go test ./...`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_env_GIT_PAGER",
			command:   `GIT_PAGER=./delete_pager git log -n 5`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_push_glob_option",
			command:   `git push --delete? origin old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_branch_glob_option",
			command:   `git branch --delete* old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_commit_brace_expansion",
			command:   `git commit -m {delete,comments}`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_wildcard_force_refspec",
			command:   `git push origin +refs/heads/*:refs/heads/*`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_wildcard_delete_refspec",
			command:   `git push origin :refs/heads/feat/*`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_wildcard_plus_colon_delete_refspec",
			command:   `git push origin +:refs/heads/*`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_with_wildcard_branch",
			command:   `git push origin --force feat/*`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_with_leading_wildcard",
			command:   `git push -f origin *`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_branch_delete_with_leading_wildcard",
			command:   `git branch -D *`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_tag_delete_with_leading_wildcard",
			command:   `git tag -d *`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_clean_force_with_leading_wildcard",
			command:   `git clean -fd *`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_reset_hard_with_dynamic_ref",
			command:   `git reset --hard $TARGET_SHA`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_checkout_force_with_leading_wildcard",
			command:   `git checkout -f *`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		// --- Untrusted inline env vars, redirects, and global options must NOT drop Git redlines ---
		{
			name:      "redline_git_branch_delete_with_GIT_PAGER",
			command:   `GIT_PAGER=cat git branch -D old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_with_untrusted_env",
			command:   `FOO=bar git push --force origin main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_reset_hard_with_dynamic_env",
			command:   `FOO=$BAR git reset --hard HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_branch_delete_with_file_redirect",
			command:   `git branch -D old > /tmp/out.txt`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_force_with_subshell",
			command:   `(git push -f origin main)`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_C_glob_branch_delete",
			command:   `git -C * branch -D old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_C_brace_push_force",
			command:   `git -C {repo} push -f origin main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_unsafe_c_branch_delete",
			command:   `git -c core.pager=cat branch -D old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_unsafe_c_send_email",
			command:   `git -c core.pager=cat send-email --to=dev@example.com HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "redline_git_separate_git_dir_reset_hard",
			command:   `git --git-dir /repo/.git reset --hard HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_unsafe_c_commit_with_comments_stays_owner_only",
			command:   `git -c core.pager=cat commit -m "Update comments"`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_C_glob_commit_with_comments_stays_owner_only",
			command:   `git -C * commit -m "Update comments"`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_env_GIT_PAGER_commit_with_comments_stays_owner_only",
			command:   `GIT_PAGER=cat git commit -m "Update comments"`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "redline_git_dynamic_git_dir_eq_branch_delete",
			command:   `git --git-dir=$GIT_DIR branch -D old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_dynamic_work_tree_eq_push_force",
			command:   `git --work-tree="$WORK" push -f origin main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_dynamic_opts_reset_hard",
			command:   `git $GIT_OPTS reset --hard HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_unknown_global_flag_branch_delete",
			command:   `git --no-optional-locks branch -D old`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_dynamic_git_dir_commit_with_comments_stays_owner_only",
			command:   `git --git-dir=$GIT_DIR commit -m "Update comments"`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "git_no_optional_locks_C_rm_status_does_not_false_positive",
			command:   `git --no-optional-locks -C rm status`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "redline_git_no_optional_locks_C_branch_reset_hard",
			command:   `git --no-optional-locks -C branch reset --hard HEAD~1`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_dynamic_git_dir_C_branch_push_force",
			command:   `git --git-dir=$GIT_DIR -C branch push -f origin main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "git_dynamic_git_dir_C_rm_status_does_not_false_positive",
			command:   `git --git-dir=$GIT_DIR -C rm status`,
			wantOwner: false,
			wantClass: "",
		},
		// --- Arbitrary interpreter heredocs / scripts MUST stay fail-closed (never allowlisted) ---
		{
			name:      "fail_closed_python3_heredoc_with_deleted_literal",
			command:   "python3 -I - <<'PY'\nfor l in lines:\n    if l.startswith(('diff --git', 'new file mode', 'deleted file mode', 'rename ')):\n        print(l)\nPY",
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_python3_script_delete_py",
			command:   `python3 delete.py --all`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_python3_inline_delete_call",
			command:   `python3 -c 'import pathlib; delete_all = True'`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]string{"command": tc.command})
			if err != nil {
				t.Fatalf("marshal command: %v", err)
			}
			ix := proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				ToolInput: raw,
			}
			why := Approval(ix)
			cls := PermissionClass(ix)
			if (why != "") != tc.wantOwner {
				t.Errorf("Approval = %q (owner=%v), want owner=%v", why, why != "", tc.wantOwner)
			}
			if cls != tc.wantClass {
				t.Errorf("PermissionClass = %q, want %q", cls, tc.wantClass)
			}
			// Invariant: routing (Approval) and PermissionClass never diverge.
			if (why != "") != cls.Valid() {
				t.Errorf("Approval/PermissionClass diverged: Approval=%q PermissionClass=%q", why, cls)
			}

			// Screen dialogs carrying the same command stay aligned too.
			screenIx := proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Do you want to proceed?",
					Command:  tc.command,
					Options:  []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}},
				},
			}
			sWhy := Screen(screenIx)
			sCls := ScreenClass(screenIx)
			if (sWhy != "") != tc.wantOwner {
				t.Errorf("Screen = %q (owner=%v), want owner=%v", sWhy, sWhy != "", tc.wantOwner)
			}
			if sCls != tc.wantClass {
				t.Errorf("ScreenClass = %q, want %q", sCls, tc.wantClass)
			}
			if (sWhy != "") != sCls.Valid() {
				t.Errorf("Screen/ScreenClass diverged: Screen=%q ScreenClass=%q", sWhy, sCls)
			}
		})
	}
}
