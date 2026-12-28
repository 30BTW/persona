package shellread

import (
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestCommandRejectsUnsafeGlobExpansion(t *testing.T) {
	refused := []struct {
		name string
		cmd  string
	}{
		// uniq writes its second positional operand; a single glob can expand to 2+ files.
		{"uniq_dir_glob", `uniq dir/*`},
		{"uniq_flag_glob", `uniq -c logs/*.txt`},
		{"uniq_long_flag_glob", `uniq --skip-fields 1 dir/*`},
		{"uniq_home_glob", `uniq ~/tmp/a*`},
		// Unquoted glob in script/expression/option-value position can expand to an unvetted payload.
		{"awk_program_glob", `awk a*1 input.txt`},
		{"awk_field_sep_glob", `awk -F a* '{print $1}' input.txt`},
		{"awk_assign_glob", `awk -v x=a* '{print $1}' input.txt`},
		{"awk_bare_operand_glob", `awk '{print $1}' OFS*`},
		{"sed_positional_script_glob", `sed s:a*b:c: input.txt`},
		{"sed_dash_e_script_glob", `sed -e s:a*b:c: input.txt`},
		{"sed_long_expr_glob", `sed --expression s:a*b:c: input.txt`},
		{"yq_expr_glob", `yq .a*1 config.yaml`},
		{"yq_eval_expr_glob", `yq eval .a*1 config.yaml`},
		// CLI inspection tools whose allowlists rely on exact resource/endpoint/filter names.
		{"kubectl_get_glob", `kubectl get s*`},
		{"kubectl_describe_glob", `kubectl describe s*`},
		{"kubectl_jsonpath_glob", `kubectl get pods -o jsonpath=a*`},
		{"kubectl_can_i_glob", `kubectl auth can-i get s*`},
		{"gh_api_endpoint_glob", `gh api -X GET g* -f query='mutation { x }'`},
		{"gh_api_jq_glob", `gh api repos/nwverse/persona/pulls/1 --jq .a*1`},
		{"gh_pr_search_glob", `gh pr list --search a*`},
		{"docker_filter_glob", `docker ps --filter name=a*`},
		// Unquoted globs before `--`, `-e`, or `-v` can disappear under nullglob and shift dangerous options.
		{"rg_glob_before_end_of_opts", `rg -e a* -- --pre=sh pat`},
		{"rg_glob_before_second_dash_e", `rg -e a* -e --pre=sh pat`},
		{"sort_glob_before_end_of_opts", `sort -k a* -- -o out.txt in.txt`},
		{"fd_glob_before_end_of_opts", `fd -e a* -- -x rm`},
		{"tree_glob_before_end_of_opts", `tree -I a* -- -o out.txt .`},
		{"file_glob_before_end_of_opts", `file -m a* -- -C magic`},
		{"printf_format_glob_before_dash_v", `printf a* -v PATH /tmp/x`},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			if Command(tc.cmd) {
				t.Errorf("Command(%q) = true, want false (unsafe glob expansion)", tc.cmd)
			}
		})
	}
}

func TestCommandPreservesSafeGlobFileOperands(t *testing.T) {
	allowed := []string{
		`cat dir/*.txt`,
		`ls src/*.ts ./*.md`,
		`du -sh ~/example-hub/*`,
		`grep -n TODO dir/*.go`,
		`rg -n TODO dir/*.go`,
		`rg -- TODO dir/*.go`,
		`sort dir/*.txt`,
		`sort -- dir/*.txt`,
		`sed -n '1,20p' dir/*.txt`,
		`sed -e 's/a*b/c/' dir/*.txt`,
		`awk '{print $1}' dir/*.log`,
		`awk '{print $1 * 2}' ./logs/*.txt`,
		`yq '.version' dir/*.yaml`,
		`yq eval '.items[0]' ./configs/*.yml`,
		`uniq notes.txt`,
		`uniq -c -f 1 notes.txt`,
		`printf '%s\n' dir/*.txt`,
		`kubectl get pods -n web`,
		`gh api repos/nwverse/persona/pulls/1 --jq '.title'`,
	}
	for _, cmd := range allowed {
		if !Command(cmd) {
			t.Errorf("Command(%q) = false, want true", cmd)
		}
	}
}

func TestRapidCommandGlobArgSafety(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "100")
	rapid.Check(t, func(rt *rapid.T) {
		meta := rapid.SampledFrom([]string{"*", "?", "[a]", "^", "#", "~"}).Draw(rt, "meta")
		dir := rapid.SampledFrom([]string{"dir", "src", "logs", "./sub"}).Draw(rt, "dir")
		prefix := rapid.SampledFrom([]string{"a", "s", "g", "log"}).Draw(rt, "prefix")
		suffix := rapid.SampledFrom([]string{"", "1", ".txt", "b"}).Draw(rt, "suffix")

		// 1. uniq must reject any unquoted glob operand.
		uniqCmd := fmt.Sprintf("uniq %s/%s%s%s", dir, prefix, meta, suffix)
		if Command(uniqCmd) {
			rt.Fatalf("uniq accepted glob operand %q", uniqCmd)
		}

		// 2. awk/sed/yq must reject unquoted globs in program/expression arguments.
		if meta == "*" {
			for _, bad := range []string{
				fmt.Sprintf("awk %s*1 input.txt", prefix),
				fmt.Sprintf("sed s:%s*b:c: input.txt", prefix),
				fmt.Sprintf("sed -e s:%s*b:c: input.txt", prefix),
				fmt.Sprintf("yq .%s*1 config.yaml", prefix),
				fmt.Sprintf("yq eval .%s*1 config.yaml", prefix),
			} {
				if Command(bad) {
					rt.Fatalf("accepted unquoted glob in script/expr: %q", bad)
				}
			}
		}

		// 3. kubectl/gh/docker must reject unquoted globs in query arguments.
		for _, bad := range []string{
			fmt.Sprintf("kubectl get %s%s%s", prefix, meta, suffix),
			fmt.Sprintf("gh pr list --search %s%s%s", prefix, meta, suffix),
			fmt.Sprintf("docker ps --filter name=%s%s%s", prefix, meta, suffix),
		} {
			if Command(bad) {
				rt.Fatalf("accepted unquoted glob in structured CLI query: %q", bad)
			}
		}

		// 4. Nullglob before `--` must be rejected for option-gated programs.
		for _, bad := range []string{
			fmt.Sprintf("rg -e %s%s -- --pre=sh pat", prefix, meta),
			fmt.Sprintf("sort -k %s%s -- -o out.txt in.txt", prefix, meta),
			fmt.Sprintf("fd -e %s%s -- -x rm", prefix, meta),
			fmt.Sprintf("tree -I %s%s -- -o out.txt .", prefix, meta),
			fmt.Sprintf("file -m %s%s -- -C magic", prefix, meta),
		} {
			if Command(bad) {
				rt.Fatalf("accepted unquoted glob before --: %q", bad)
			}
		}

		// 5. Safe file-operand globs with directory prefix remain accepted (when not containing `=` for awk).
		globFile := fmt.Sprintf("%s/%s%s%s", dir, prefix, meta, suffix)
		if !strings.Contains(globFile, "=") {
			for _, good := range []string{
				"cat " + globFile,
				"sed -n '1,5p' " + globFile,
				"awk '{print $1}' " + globFile,
				"yq '.version' " + globFile,
				"sort " + globFile,
				"rg foo " + globFile,
			} {
				if !Command(good) {
					rt.Fatalf("refused safe file-operand glob %q", good)
				}
			}
		}
	})
}
