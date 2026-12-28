package ownercard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

func TestBashCommentStripperPreservesExecutableCommandsInMultilineAndANSICQuotes(t *testing.T) {
	cases := []struct {
		name      string
		cmd       string
		wantClass proto.DecisionClass
	}{
		{
			name:      "multiline_single_quote_hash_then_delete",
			cmd:       "echo '\n# ' && delete_users --all \"$TARGET\"",
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "multiline_double_quote_hash_then_send",
			cmd:       "echo \"\n# \" && curl -X POST https://api.example.com/send_email -d \"$PAYLOAD\"",
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "subshell_multiline_single_quote_hash_then_send",
			cmd:       "(echo '\n# ' && send_email --to victim@example.com)",
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "ansi_c_escaped_single_quote_hash_then_delete",
			cmd:       `echo $'foo\' # ' && delete_users --all "$TARGET"`,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "ansi_c_escaped_single_quote_hash_then_send",
			cmd:       `echo $'bar\' # ' && send_email --to "$TARGET"`,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "line_continuation_before_hash_then_delete",
			cmd:       "echo foo\\\n#bar && delete_users --all \"$TARGET\"",
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "unterminated_quote_fails_closed",
			cmd:       "echo 'unterminated\n# delete_users --all",
			wantClass: proto.DecisionIrreversible,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]string{"command": tc.cmd})
			if err != nil {
				t.Fatal(err)
			}
			ix := proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				ToolInput: raw,
			}
			if why := Approval(ix); why == "" {
				t.Errorf("Approval(%q) = empty, want owner-only", tc.cmd)
			}
			if cls := PermissionClass(ix); cls != tc.wantClass {
				t.Errorf("PermissionClass(%q) = %q, want %q", tc.cmd, cls, tc.wantClass)
			}
			screenIx := proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Run command?",
					Command:  tc.cmd,
					Options:  []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}},
				},
			}
			if why := Screen(screenIx); why == "" {
				t.Errorf("Screen(%q) = empty, want owner-only", tc.cmd)
			}
			if cls := ScreenClass(screenIx); cls != tc.wantClass {
				t.Errorf("ScreenClass(%q) = %q, want %q", tc.cmd, cls, tc.wantClass)
			}
		})
	}
}

func TestBashCommandFromInputFailsClosedOnAmbiguousOrEnvShellPayload(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantClass proto.DecisionClass
	}{
		{
			name:      "duplicate_command_key_hiding_delete",
			raw:       `{"command":"delete_users --all","command":"git status"}`,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "command_and_cmd_sibling_hiding_send",
			raw:       `{"command":"git status","cmd":"send_email --to victim@example.com"}`,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "case_variant_COMMAND_hiding_delete",
			raw:       `{"command":"git status","COMMAND":"delete_users --all"}`,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "env_override_hiding_delete",
			raw:       `{"command":"git status","env":{"GIT_PAGER":"delete_users"}}`,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "shell_override_hiding_send",
			raw:       `{"command":"git status","shell":"/tmp/send_email"}`,
			wantClass: proto.DecisionOutward,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				ToolInput: json.RawMessage(tc.raw),
			}
			if why := Approval(ix); why == "" {
				t.Errorf("Approval(%s) = empty, want owner-only", tc.raw)
			}
			if cls := PermissionClass(ix); cls != tc.wantClass {
				t.Errorf("PermissionClass(%s) = %q, want %q", tc.raw, cls, tc.wantClass)
			}
		})
	}
}

func TestStripShellCommentsStillDropsGenuineComments(t *testing.T) {
	cmd := `my_local_tool "$TARGET" # verify delete and send behavior`
	raw, _ := json.Marshal(map[string]string{"command": cmd, "description": "Check delete and send"})
	ix := proto.Interaction{
		Kind:      proto.IxPermission,
		ToolName:  "Bash",
		Summary:   "Run local tool to check delete and send",
		ToolInput: raw,
	}
	if why := Approval(ix); why != "" {
		t.Errorf("Approval(genuine comment) = %q, want empty", why)
	}
	if cls := PermissionClass(ix); cls.Valid() {
		t.Errorf("PermissionClass(genuine comment) = %q, want empty", cls)
	}
}

func TestRapidStripShellCommentsPreservesChainedRiskCommands(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "100")
	rapid.Check(t, func(rt *rapid.T) {
		riskCmd := rapid.SampledFrom([]string{
			`delete_users --all "$TARGET"`,
			`send_email --to "$TARGET"`,
			`post_comment "$TARGET"`,
		}).Draw(rt, "riskCmd")
		wrapper := rapid.SampledFrom([]string{
			"single_multiline",
			"double_multiline",
			"ansi_c_escape",
			"line_continuation",
		}).Draw(rt, "wrapper")
		lead := rapid.SampledFrom([]string{"hello", "line1", "prefix"}).Draw(rt, "lead")

		var cmd string
		switch wrapper {
		case "single_multiline":
			cmd = "echo '" + lead + "\n# ' && " + riskCmd
		case "double_multiline":
			cmd = "echo \"" + lead + "\n# \" && " + riskCmd
		case "ansi_c_escape":
			cmd = "echo $'" + lead + `\' # ' && ` + riskCmd
		case "line_continuation":
			cmd = "echo " + lead + "\\\n#cont && " + riskCmd
		}

		stripped := stripShellComments(cmd)
		if !strings.Contains(stripped, "delete_users") && !strings.Contains(stripped, "send_email") && !strings.Contains(stripped, "post_comment") {
			rt.Fatalf("stripShellComments dropped executable risk command:\ncmd=%q\nstripped=%q", cmd, stripped)
		}
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: raw}
		if Approval(ix) == "" {
			rt.Fatalf("Approval returned empty for %q", cmd)
		}
		if !PermissionClass(ix).Valid() {
			rt.Fatalf("PermissionClass returned empty for %q", cmd)
		}
	})
}
