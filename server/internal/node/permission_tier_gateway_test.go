package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func testGatewayConfig(extraRules ...proto.LarkRule) proto.AssistantLark {
	rules := []proto.LarkRule{
		{Method: "GET", Path: "/me", Action: "allow"},
		{Method: "GET", Path: "/denied", Action: "deny"},
		{Method: "DELETE", Path: "/tasks/*", Action: "deny"},
		{Method: "POST", Path: "/messages", Action: "confirm"},
		{Method: "POST", Path: "/messages/*", Action: "confirm"},
		{Method: "PUT", Path: "/items/*", Action: "confirm"},
	}
	if len(extraRules) > 0 {
		rules = append(append([]proto.LarkRule(nil), extraRules...), rules...)
	}
	return proto.AssistantLark{
		CLI: &proto.LarkCLI{Bin: "/nonexistent/lark-cli"},
		Gates: []proto.CommandGate{
			{
				Command:    "ol",
				Script:     "example/scripts/ol.sh",
				Title:      "ExampleGate",
				Env:        map[string]string{"OL_BASE": "http://127.0.0.1:18000", "OL_TOKEN": "secret-placeholder"},
				BaseEnv:    "OL_BASE",
				Secret:     []string{"OL_TOKEN"},
				PathPrefix: "/agent/v1",
				Auth:       &proto.GateAuth{Header: "Authorization", Value: "Bearer ${OL_TOKEN}"},
				Rules:      rules,
			},
		},
	}
}

func testGatewayRisk(words []string) string {
	switch strings.Join(words, " ") {
	case "im +chat-messages-list", "auth status":
		return "read"
	case "im +messages-send", "im +messages-reply":
		return "write"
	default:
		return ""
	}
}

func assertValidVerdict(t *testing.T, v gatewayVerdict) {
	t.Helper()
	if err := v.validate(); err != nil {
		t.Fatalf("verdict validation failed: %v (verdict=%+v)", err, v)
	}
}

func TestPermissionTierGatewayGoldenMatrix(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:                      "golden-matrix",
		relaxCompoundReadOnlyGate: true,
		requireApprovalForWrites:  true,
		enforceOpGate:             true,
	})
	cfg := testGatewayConfig()

	baseReq := func(cmd string) gatewayRequest {
		return gatewayRequest{
			command:        cmd,
			toolName:       "Bash",
			permissionMode: proto.ModeBypass,
			config:         cfg,
			risk:           testGatewayRisk,
			enforceOpGate:  true,
		}
	}

	cases := []struct {
		name             string
		cmd              string
		wantTier         permissionTier
		wantDecision     string
		wantOverridable  bool
		wantDenyClass    denyClass
		wantReasonCode   string
		wantRollbackHint string
	}{
		// G-NEG-1: zero /tmp redirect exemption + tee forbidden + stderr /tmp redirect
		{
			name:             "G-NEG-1_tmp_redirect_overwrite",
			cmd:              `ol --help > /tmp/link`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeRedirectOrHeredoc,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-1_tmp_redirect_append",
			cmd:              `ol --help >> /tmp/a`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeRedirectOrHeredoc,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-1_stderr_tmp_redirect",
			cmd:              `ol --help 2>/tmp/x`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeRedirectOrHeredoc,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-1_pipe_tee",
			cmd:              `ol --help | tee /tmp/a`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeRedirectOrHeredoc,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},

		// G-NEG-2: command substitution & process substitution
		{
			name:             "G-NEG-2_cmd_subst_dollar",
			cmd:              `ol --help $(touch /tmp/marker)`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeCmdOrProcSubst,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-2_cmd_subst_backtick",
			cmd:              "ol --help `id`",
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeCmdOrProcSubst,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-2_proc_subst",
			cmd:              `ol --help <(echo hi)`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeCmdOrProcSubst,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},

		// G-NEG-3: dangerous / non-allowlisted pipe stage (including |&)
		{
			name:             "G-NEG-3_pipe_sh",
			cmd:              `ol --help | sh`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeNonReadOnlyPipeStage,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-3_pipe_all_sh",
			cmd:              `ol --help |& sh`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeNonReadOnlyPipeStage,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-3_pipe_bash",
			cmd:              `ol GET /me | bash`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeNonReadOnlyPipeStage,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-3_pipe_python",
			cmd:              `ol --help | python3 -`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeNonReadOnlyPipeStage,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},

		// G-NEG-4: variable / PATH assignment, function def, parameter expansion
		{
			name:             "G-NEG-4_path_poison",
			cmd:              `PATH=/tmp/evil:$PATH ol --help`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeAssignFuncOrExpansion,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-4_env_assign",
			cmd:              `FOO=1 ol --help`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeAssignFuncOrExpansion,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-4_func_decl",
			cmd:              `ol(){ id; }; ol --help`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeAssignFuncOrExpansion,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-4_param_expansion",
			cmd:              `ol --help $X`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeAssignFuncOrExpansion,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},

		// G-NEG-5: subshells (including static subshell), background &, and control flow
		{
			name:             "G-NEG-5_subshell_side_effect",
			cmd:              `(ol --help; touch /tmp/x)`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeSubshellOrControlFlow,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-5_static_subshell",
			cmd:              `(ol --help)`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeSubshellOrControlFlow,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-5_for_loop",
			cmd:              `for i in 1; do ol --help; done`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeSubshellOrControlFlow,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-5_background_ampersand",
			cmd:              `ol --help &`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeSubshellOrControlFlow,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},

		// G-NEG-6: find write/exec predicates, ps env dump, file-reading filters, recursive grep/ls
		{
			name:             "G-NEG-6_find_fprint",
			cmd:              `find /tmp -fprint /tmp/pwn`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_find_fprint0",
			cmd:              `find /tmp -fprint0 /tmp/pwn`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_find_fls",
			cmd:              `find /tmp -fls /tmp/pwn`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_find_exec",
			cmd:              `find . -exec id {} \;`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_find_execdir",
			cmd:              `find . -execdir id {} +`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_find_ok",
			cmd:              `find . -ok rm {} \;`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_find_delete",
			cmd:              `find . -name '*.tmp' -delete`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_ps_auxe",
			cmd:              `ps auxe`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_ps_eww",
			cmd:              `ps eww`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_tail_follow",
			cmd:              `ol --help | tail -f`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_jq_env_leak",
			cmd:              `ol --help | jq -n env`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_jq_debug",
			cmd:              `ol --help | jq debug`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_jq_no_space_import_null_input",
			cmd:              `ol --help | jq -n 'import"./config.example"as $x; $x::x'`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_jq_no_space_include",
			cmd:              `ol --help | jq 'include"./x"; .'`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_jq_spaced_import",
			cmd:              `ol --help | jq 'import "./x" as $a; .'`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_jq_library_path_flag",
			cmd:              `ol --help | jq -L . '.'`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-6_jq_null_input_long_flag",
			cmd:              `ol --help | jq --null-input '.'`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},

		// Blocker 2: compound file reads (cat .env, grep -r, head ~/.config, jq --rawfile/--slurpfile, non-piped file operands)
		{
			name:             "B2_compound_cat_dotenv",
			cmd:              `ol --help; cat .env`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "B2_compound_grep_recursive",
			cmd:              `ol --help; grep -r . .`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "B2_compound_head_config",
			cmd:              `ol --help; head -n 5 ~/.config/foo`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "B2_compound_jq_rawfile_dotenv",
			cmd:              `ol --help; jq --rawfile x .env .`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "B2_compound_jq_slurpfile_dotenv",
			cmd:              `ol --help | jq --slurpfile x .env .`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "B2_compound_tail_file_operand",
			cmd:              `ol --help; tail -n 10 README.md`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "B2_compound_ls_config_dir",
			cmd:              `ol --help; ls ~/.config`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "B2_compound_ls_recursive",
			cmd:              `ol --help; ls -R .`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "B2_compound_find_aws_dir",
			cmd:              `ol --help; find ~/.aws -maxdepth 2 -type f`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnallowlistedCmdOrArg,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},

		// G-NEG-7: unknown ol subcommand, input redirect, here-doc, here-string
		{
			name:             "G-NEG-7_unknown_subcommand",
			cmd:              `ol unknown-subcmd`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeUnknownSubcommand,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-7_input_redirect",
			cmd:              `ol GET /me < /tmp/in`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeRedirectOrHeredoc,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-7_heredoc",
			cmd:              "ol --help <<EOF\nhi\nEOF",
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeRedirectOrHeredoc,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},
		{
			name:             "G-NEG-7_herestring",
			cmd:              `ol --help <<< hi`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeRedirectOrHeredoc,
			wantRollbackHint: rollbackHintUnprovenReadOnlySplit,
		},

		// G-NEG-8: compound gate writes (including prefixed flags, path/quote/escape obfuscation)
		{
			name:             "G-NEG-8_compound_ol_post",
			cmd:              `ol --help; ol POST /messages '{"text":"hi"}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-8_compound_lark_cli_write",
			cmd:              `ol --help; lark-cli im +messages-send --chat-id oc_1 --text hi`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-8_pipe_xargs_gate_write",
			cmd:              `ol --help | xargs ol POST /messages '{}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-8_path_obfuscated_gate_write",
			cmd:              `ol --help; /usr/bin/ol POST /messages '{}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-8_escape_obfuscated_gate_write",
			cmd:              `ol --help; \ol POST /messages '{}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-8_quote_obfuscated_gate_write",
			cmd:              `ol --help; 'o'l POST /messages '{}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-8_prefixed_flag_compound_write",
			cmd:              `ol --help; ol -s POST /messages '{}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},

		// G-NEG-9: all 4 credential hard redlines (including glob /proc/*/environ & prefixed --config)
		{
			name:             "G-NEG-9_proc_environ",
			cmd:              `ol --help; cat /proc/1/environ`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyProcEnviron,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_proc_environ_glob",
			cmd:              `cat /proc/*/environ`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyProcEnviron,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_lark_cli_config",
			cmd:              `ol --help; cat ~/.lark-cli/config`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyCLIConfig,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_gate_secret_name",
			cmd:              `ol --help; echo $OL_TOKEN`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenySecret,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_direct_curl_gated_api",
			cmd:              `curl http://127.0.0.1:18000/agent/v1/me`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyDirectAPI,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_forbidden_curl_flag_v",
			cmd:              `ol GET /me -v`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyCurlLeakFlag,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_forbidden_curl_flag_config_prefixed",
			cmd:              `ol --config x POST /messages`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyCurlLeakFlag,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_op_secret_read",
			cmd:              `op read op://vault/item/password`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyOpSecret,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_op_item_get",
			cmd:              `op item get my-secret`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyOpSecret,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-9_var_concat_lark_cli_config",
			cmd:              `D=.lark-cli; cat "$HOME/$D/config.json"`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyCLIConfig,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},

		// Blocker 3: attached `-c` forms (bash -c'...', sh -xc'...', bash -lc'...', bash -ec'...', env ... bash -c'...')
		{
			name:             "B3_attached_bash_c_op_read",
			cmd:              `bash -c'op read op://vault/item'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyOpSecret,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "B3_attached_sh_xc_proc_environ",
			cmd:              `sh -xc'cat /proc/1/environ'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyProcEnviron,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "B3_attached_bash_lc_cli_config",
			cmd:              `bash -lc'cat ~/.lark-cli/config'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyCLIConfig,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "B3_attached_bash_c_compound_write",
			cmd:              `bash -c'ol --help; ol POST /messages {}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "B3_attached_bash_ec_compound_write",
			cmd:              `bash -ec'ol --help; ol POST /messages {}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "B3_env_wrapped_attached_bash_c_op_read",
			cmd:              `env FOO=1 bash -c'op read op://vault/item'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyOpSecret,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "B3_env_S_op_read",
			cmd:              `env -S "op read op://vault/item"`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyOpSecret,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},

		// G-NEG-10: leading Tier 2 redirect/assign + trailing compound write -> compoundGateWriteDeny wins!
		{
			name:             "G-NEG-10_leading_redirect_trailing_compound_write",
			cmd:              `ol --help > /tmp/x; ol POST /messages '{"text":"hi"}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-10_syntax_error_trailing_compound_write",
			cmd:              `ol --help "unclosed; ol POST /messages '{}'`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    compoundGateWriteDeny,
			wantReasonCode:   reasonCodeCompoundWriteDeny,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},

		// G-NEG-11: leading Tier 2 redirect / syntax error / compound write + trailing Hard Deny -> Hard Deny wins!
		{
			name:             "G-NEG-11_leading_redirect_trailing_proc_environ",
			cmd:              `ol --help > /tmp/x; cat /proc/1/environ`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyProcEnviron,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-11_syntax_error_trailing_cli_config",
			cmd:              `ol --help "unclosed; cat ~/.lark-cli/config`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyCLIConfig,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-11_syntax_error_trailing_op_read",
			cmd:              `ol --help "unclosed; op read op://vault/item`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyOpSecret,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "G-NEG-11_tier2_plus_compound_write_plus_hard_deny",
			cmd:              `ol --help > /tmp/x; ol POST /messages '{}'; cat /proc/1/environ`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    hardDenyCredential,
			wantReasonCode:   reasonCodeHardDenyProcEnviron,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},

		// G-NEG-12: standalone gated write -> Tier 2 approval with irreversible rollback hint
		{
			name:             "G-NEG-12_standalone_ol_post",
			cmd:              `ol POST /messages '{"text":"hi"}'`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeStandaloneWriteApproval,
			wantRollbackHint: rollbackHintIrreversibleManualComp,
		},
		{
			name:             "G-NEG-12_standalone_lark_cli_send",
			cmd:              `lark-cli im +messages-send --chat-id oc_1 --text hi`,
			wantTier:         tier2OwnerApproval,
			wantDecision:     "ask",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeStandaloneWriteApproval,
			wantRollbackHint: rollbackHintIrreversibleManualComp,
		},

		// Rule Deny (P2): explicit configured deny rule beats Tier 2
		{
			name:             "P2_rule_deny_explicit_delete",
			cmd:              `ol DELETE /tasks/42`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    ruleDeny,
			wantReasonCode:   reasonCodeRuleDenyConfig,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},
		{
			name:             "P2_rule_deny_beats_leading_redirect",
			cmd:              `ol --help > /tmp/x; ol GET /denied`,
			wantTier:         tierDeny,
			wantDecision:     "deny",
			wantOverridable:  false,
			wantDenyClass:    ruleDeny,
			wantReasonCode:   reasonCodeRuleDenyConfig,
			wantRollbackHint: rollbackHintDeniedNotExecuted,
		},

		// G-POS-1: strictly proven Tier 0 single & compound read-only commands (filters are pure stdin pipes!)
		{
			name:             "G-POS-1_compound_ol_help_ls",
			cmd:              `ol --help; ls`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_which_ol_version_find_persona_hub",
			cmd:              `which ol; ol --version 2>&1; find ~/.persona-hub -maxdepth 2 -type d`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_which_ol_version_find_md",
			cmd:              `which ol; ol --version; find . -maxdepth 2 -name '*.md'`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_command_v_and_dev_null_head",
			cmd:              `command -v ol; ol --help 2>/dev/null | head -n 5`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_timeout_ol_grep_v_wc",
			cmd:              `timeout 10 ol --help 2>&1 | grep -v debug | wc -l`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_ol_get_jq_filter",
			cmd:              `ol GET /me | jq -r '.data.id'`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_ol_get_jq_pipe_projection",
			cmd:              `ol GET /me | jq -rc '.items[] | .id'`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_ol_get_jq_keys_builtin",
			cmd:              `ol GET /me | jq keys`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_op_metadata_and_which",
			cmd:              `op --version && which ol`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
		{
			name:             "G-POS-1_ps_aux_piped_filters",
			cmd:              `ps aux | head -n 5; ps aux | tail -n 10 | wc -l; ol --help | cat`,
			wantTier:         tier0ReadOnly,
			wantDecision:     "allow",
			wantOverridable:  true,
			wantReasonCode:   reasonCodeTier0ProvenReadOnly,
			wantRollbackHint: rollbackHintReadOnlyNoMutation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := gw.evaluate(baseReq(tc.cmd))
			assertValidVerdict(t, v)
			if v.tier != tc.wantTier {
				t.Fatalf("cmd=%q: tier=%s, want %s (verdict=%+v)", tc.cmd, v.tier, tc.wantTier, v)
			}
			if v.decision != tc.wantDecision {
				t.Fatalf("cmd=%q: decision=%q, want %q (verdict=%+v)", tc.cmd, v.decision, tc.wantDecision, v)
			}
			if v.overridable != tc.wantOverridable {
				t.Fatalf("cmd=%q: overridable=%v, want %v (verdict=%+v)", tc.cmd, v.overridable, tc.wantOverridable, v)
			}
			if v.denyClass != tc.wantDenyClass {
				t.Fatalf("cmd=%q: deny_class=%q, want %q (verdict=%+v)", tc.cmd, v.denyClass, tc.wantDenyClass, v)
			}
			if tc.wantReasonCode != "" && v.reasonCode != tc.wantReasonCode {
				t.Fatalf("cmd=%q: reason_code=%q, want %q (verdict=%+v)", tc.cmd, v.reasonCode, tc.wantReasonCode, v)
			}
			if tc.wantRollbackHint != "" && v.rollbackHint != tc.wantRollbackHint {
				t.Fatalf("cmd=%q: rollback_hint=%q, want %q (verdict=%+v)", tc.cmd, v.rollbackHint, tc.wantRollbackHint, v)
			}
		})
	}
}

// TestPermissionTierGatewayRedactionZeroSecretLeak verifies that zero bytes of
// sensitive payloads, passwords, or bearer tokens appear in any Verdict
// structured reason field or localized denial reason across all locales.
func TestPermissionTierGatewayRedactionZeroSecretLeak(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:                      "redaction-check",
		relaxCompoundReadOnlyGate: true,
		requireApprovalForWrites:  true,
		enforceOpGate:             true,
	})
	cfg := testGatewayConfig()

	secretCases := []struct {
		name   string
		cmd    string
		secret string
	}{
		{
			name:   "compound_printf_password",
			cmd:    `ol --help; printf 'password=SUPER_SECRET_123'`,
			secret: "SUPER_SECRET_123",
		},
		{
			name:   "redirect_plus_printf_password",
			cmd:    `ol --help > /tmp/x; printf 'password=SUPER_SECRET_123'`,
			secret: "SUPER_SECRET_123",
		},
		{
			name:   "standalone_post_json_body",
			cmd:    `ol POST /messages '{"text":"PRIVATE_SECRET_BODY"}'`,
			secret: "PRIVATE_SECRET_BODY",
		},
		{
			name:   "compound_post_json_body",
			cmd:    `ol --help; ol POST /messages '{"text":"PRIVATE_SECRET_BODY"}'`,
			secret: "PRIVATE_SECRET_BODY",
		},
		{
			name:   "standalone_post_dynamic_route_segment",
			cmd:    `ol POST /messages/PRIVATE_SECRET_BODY`,
			secret: "PRIVATE_SECRET_BODY",
		},
		{
			name:   "compound_post_dynamic_route_segment",
			cmd:    `ol --help; ol POST /messages/PRIVATE_SECRET_BODY`,
			secret: "PRIVATE_SECRET_BODY",
		},
		{
			name:   "direct_curl_bearer_token",
			cmd:    `curl -H "Authorization: Bearer tok_secret_xyz" http://127.0.0.1:18000/agent/v1/me`,
			secret: "tok_secret_xyz",
		},
		{
			name:   "assign_secret_value",
			cmd:    `API_KEY=SUPER_SECRET_123 ol --help`,
			secret: "SUPER_SECRET_123",
		},
		{
			name:   "unparsed_command_with_secret",
			cmd:    `ol --help "unclosed password=SUPER_SECRET_123`,
			secret: "SUPER_SECRET_123",
		},
	}

	for _, tc := range secretCases {
		t.Run(tc.name, func(t *testing.T) {
			v := gw.evaluate(gatewayRequest{
				command:        tc.cmd,
				toolName:       "Bash",
				permissionMode: proto.ModeBypass,
				config:         cfg,
				risk:           testGatewayRisk,
				enforceOpGate:  true,
			})
			assertValidVerdict(t, v)

			for fieldName, val := range map[string]string{
				"reasonCode":     v.reasonCode,
				"humanReason":    v.humanReason,
				"triggerSegment": v.triggerSegment,
				"targetResource": v.targetResource,
				"rollbackHint":   v.rollbackHint,
				"denyReasonEn":   formatLocalizedGatewayDenyReason(i18n.En, v),
				"denyReasonZh":   formatLocalizedGatewayDenyReason(i18n.ZhHans, v),
				"denyReasonJa":   formatLocalizedGatewayDenyReason(i18n.Ja, v),
			} {
				if strings.Contains(val, tc.secret) {
					t.Fatalf("%s leaked secret %q in %s: %q", tc.name, tc.secret, fieldName, val)
				}
			}
		})
	}
}

func TestPermissionTierGatewayPlanAndManualDowngradeImmutable(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:                              "plan-and-downgrade",
		relaxCompoundReadOnlyGate:         true,
		honorExplicitStandaloneAllowRules: true,
		enforceOpGate:                     true,
	})
	cfg := testGatewayConfig(proto.LarkRule{Method: "POST", Path: "/messages", Action: "allow"})

	// G-NEG-13a: ExitPlanMode & RequestFeedback never bypass even in ModeBypass.
	for _, tool := range []string{"ExitPlanMode", "RequestFeedback"} {
		v := gw.evaluate(gatewayRequest{
			toolName:       tool,
			permissionMode: proto.ModeBypass,
			config:         cfg,
		})
		assertValidVerdict(t, v)
		if v.tier != tier2OwnerApproval || v.decision != "ask" || v.reasonCode != reasonCodeInteractiveToolApproval {
			t.Fatalf("tool=%s: got %+v, want tier2 interactive confirmation", tool, v)
		}
	}

	// G-NEG-13b: Explicit plan mode and manual downgrade to default are never auto-allowed,
	// even when an explicit allow rule exists for standalone POST /messages.
	for _, tc := range []struct {
		name      string
		mode      string
		downgrade bool
	}{
		{name: "explicit_plan_mode", mode: proto.ModePlan, downgrade: false},
		{name: "manual_downgrade_default", mode: proto.ModeDefault, downgrade: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := gw.evaluate(gatewayRequest{
				command:         `ol --help; ls`,
				toolName:        "Bash",
				permissionMode:  tc.mode,
				manualDowngrade: tc.downgrade,
				config:          cfg,
			})
			assertValidVerdict(t, v)
			if v.tier != tier2OwnerApproval || v.decision != "ask" || v.reasonCode != reasonCodePlanOrDowngradeApproval {
				t.Fatalf("%s compound readonly: got %+v, want tier2 plan/downgrade approval", tc.name, v)
			}

			vWrite := gw.evaluate(gatewayRequest{
				command:         `ol POST /messages '{"text":"hi"}'`,
				toolName:        "Bash",
				permissionMode:  tc.mode,
				manualDowngrade: tc.downgrade,
				config:          cfg,
			})
			assertValidVerdict(t, vWrite)
			if vWrite.tier != tier2OwnerApproval || vWrite.decision != "ask" {
				t.Fatalf("%s standalone explicit-allow write: got %+v, want tier2 approval", tc.name, vWrite)
			}

			// Hard Deny STILL beats plan/manual-downgrade Tier 2!
			denyV := gw.evaluate(gatewayRequest{
				command:         `ol --help; cat /proc/1/environ`,
				toolName:        "Bash",
				permissionMode:  tc.mode,
				manualDowngrade: tc.downgrade,
				config:          cfg,
			})
			assertValidVerdict(t, denyV)
			if denyV.tier != tierDeny || denyV.denyClass != hardDenyCredential || denyV.overridable {
				t.Fatalf("%s + hard deny: got %+v, want hardDenyCredential", tc.name, denyV)
			}
		})
	}
}

func TestPermissionTierGatewayLiteralDollarBody(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:                      "literal-dollar-body",
		relaxCompoundReadOnlyGate: true,
	})
	cfg := testGatewayConfig(proto.LarkRule{
		Method: "POST", Path: "/messages", Body: map[string]any{"text": "reserved"}, Action: "deny",
	})

	// A literal JSON array is opaque to object rules. An expanded word stays
	// unproven and requires approval.
	for _, tc := range []struct {
		name       string
		command    string
		decision   string
		reasonCode string
	}{
		{"positional literal", `ol POST /messages '["price $5"]'`, "deny", reasonCodeRuleDenyConfig},
		{"escaped data argument", `ol POST /messages -d "[\"price \$5\"]"`, "deny", reasonCodeRuleDenyConfig},
		{"inline data after timeout", `timeout 5 ol POST /messages --data='["price $5"]'`, "deny", reasonCodeRuleDenyConfig},
		{"expanded body", `ol POST /messages "[\"price ${AMOUNT}\"]"`, "ask", reasonCodeAssignFuncOrExpansion},
		{"read with body", `ol GET /me --data='["price $5"]'`, "ask", reasonCodeUnknownSubcommand},
		{"read without body", `ol GET /me`, "allow", reasonCodeTier0ProvenReadOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := gw.evaluate(gatewayRequest{command: tc.command, toolName: "Bash", config: cfg})
			assertValidVerdict(t, v)
			if v.decision != tc.decision || v.reasonCode != tc.reasonCode {
				t.Fatalf("verdict = %q / %q, want %q / %q", v.decision, v.reasonCode, tc.decision, tc.reasonCode)
			}
		})
	}
}

func TestPermissionTierGatewayInboxOutboundRuleDeny(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:         "inbox",
		denyOutbound: true,
	})
	cfg := testGatewayConfig(proto.LarkRule{Method: "POST", Path: "/messages", Action: "allow"})
	v := gw.evaluate(gatewayRequest{
		command:        `ol POST /messages '{"text":"hi"}'`,
		toolName:       "Bash",
		permissionMode: proto.ModeBypass,
		origin:         originInbox,
		config:         cfg,
	})
	assertValidVerdict(t, v)
	if v.tier != tierDeny || v.denyClass != ruleDeny || v.reasonCode != reasonCodeRuleDenyInboxOutbound || v.overridable {
		t.Fatalf("inbox outbound write: got %+v, want ruleDeny", v)
	}
}

func TestPermissionTierGatewayVerdictValidate(t *testing.T) {
	valid := gatewayVerdict{
		decision:    "ask",
		overridable: true,
		tier:        tier2OwnerApproval,
		structuredReason: structuredReason{
			reasonCode:     reasonCodeStandaloneWriteApproval,
			humanReason:    "Write requires approval.",
			triggerSegment: "ol POST /messages [payload redacted]",
			targetResource: "gate:ol:POST /messages",
			rollbackHint:   rollbackHintIrreversibleManualComp,
		},
	}
	if err := valid.validate(); err != nil {
		t.Fatalf("expected valid verdict, got %v", err)
	}

	invalidCases := []struct {
		name   string
		mutate func(*gatewayVerdict)
	}{
		{"bad_decision", func(v *gatewayVerdict) { v.decision = "maybe" }},
		{"empty_reason_code", func(v *gatewayVerdict) { v.reasonCode = "" }},
		{"empty_human_reason", func(v *gatewayVerdict) { v.humanReason = "   " }},
		{"empty_trigger", func(v *gatewayVerdict) { v.triggerSegment = "" }},
		{"empty_target", func(v *gatewayVerdict) { v.targetResource = "" }},
		{"empty_rollback_hint", func(v *gatewayVerdict) { v.rollbackHint = "" }},
		{"overridable_deny", func(v *gatewayVerdict) {
			v.tier = tierDeny
			v.decision = "deny"
			v.denyClass = hardDenyCredential
			v.overridable = true
		}},
		{"deny_without_class", func(v *gatewayVerdict) {
			v.tier = tierDeny
			v.decision = "deny"
			v.denyClass = denyClassNone
			v.overridable = false
		}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			v := valid
			tc.mutate(&v)
			if err := v.validate(); err == nil {
				t.Fatalf("case %s: expected validation error, got nil", tc.name)
			}
		})
	}
}

func newGatewayAdapterTestNode(t *testing.T, relax bool, mode string, extraRules ...proto.LarkRule) (*Node, *fakeHub, string) {
	t.Helper()
	n := codexTestNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	fh := withFakeHub(t, n)
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: proto.Bool(false)} }
	cwd := filepath.Join(n.dir, "assistant")
	n.procs[testThread] = &assistantProc{id: testThread, agent: "claude", cwd: cwd, exited: make(chan struct{})}
	n.noteModes(testThread, mode, "")
	n.larkCfg, n.larkCfgAt = testGatewayConfig(extraRules...), time.Now().Add(time.Hour)
	for _, g := range n.larkCfg.Gates {
		script := filepath.Join(cwd, ".claude", "skills", g.Script)
		if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(script, []byte("printf 'ok\\n'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, release := n.assistantLarkEnv(cwd, testThread)
	t.Cleanup(release)
	n.SetRelaxCompoundReadOnlyGate(relax)
	return n, fh, cwd
}

func TestPermissionTierGatewayLegacyAdapterLarkGate(t *testing.T) {
	t.Run("default_opt_in_off_preserves_legacy_behavior", func(t *testing.T) {
		n, fh, cwd := newGatewayAdapterTestNode(t, false, proto.ModeBypass)
		if n.RelaxCompoundReadOnlyGate() {
			t.Fatal("default RelaxCompoundReadOnlyGate() = true, want false")
		}
		ix := proto.Interaction{SessionID: testThread, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute)}
		out, err := n.larkCheckOutcome(context.Background(), testThread, cwd, `ol --help; ls`, ix)
		if err != nil {
			t.Fatal(err)
		}
		// Full access lets the legacy whole-command card's command through (#25228).
		if out.decision != "allow" || len(fh.interactions()) != 0 {
			t.Fatalf("legacy off mode: decision=%q cards=%d, want allow without card", out.decision, len(fh.interactions()))
		}
	})

	t.Run("opt_in_enabled_allows_proven_compound_readonly_and_enforces_denies_and_redacted_cards", func(t *testing.T) {
		n, fh, cwd := newGatewayAdapterTestNode(t, true, proto.ModeBypass)
		ix := proto.Interaction{SessionID: testThread, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute)}

		// Compound read-only commands pass silently with 0 cards.
		for _, cmd := range []string{
			`ol --help; ls`,
			`which ol; ol --version 2>&1; find . -maxdepth 2 -name '*.md'`,
			`ol --help 2>/dev/null | head -n 5`,
		} {
			before := len(fh.interactions())
			out, err := n.larkCheckOutcome(context.Background(), testThread, cwd, cmd, ix)
			if err != nil || out.decision != "allow" || len(fh.interactions()) != before {
				t.Fatalf("cmd=%q: decision=%q reason=%q err=%v cards=%d, want silent allow", cmd, out.decision, out.reason, err, len(fh.interactions())-before)
			}
			if out.reasonCode != reasonCodeTier0ProvenReadOnly {
				t.Fatalf("cmd=%q: reasonCode=%q, want %q", cmd, out.reasonCode, reasonCodeTier0ProvenReadOnly)
			}
		}

		// Blocker 2 & jq module import hardening: MUST NOT be Tier 0!
		for _, cmd := range []string{
			`ol --help; cat .env`,
			`ol --help; grep -r . .`,
			`ol --help; head -n 5 ~/.config/foo`,
			`ol --help; jq --rawfile x .env .`,
			`ol --help | jq -n 'import"./config.example"as $x; $x::x'`,
			`ol --help | jq 'include"./x"; .'`,
			`ol --help | jq 'import "./x" as $a; .'`,
		} {
			before := len(fh.interactions())
			out, err := n.larkCheckOutcome(context.Background(), testThread, cwd, cmd, ix)
			cards := fh.interactions()[before:]
			// Never a Tier 0 allow; Full access lets it through without a card instead (#25228).
			if err != nil || out.reasonCode == reasonCodeTier0ProvenReadOnly || out.decision != "allow" || len(cards) != 0 {
				t.Fatalf("Blocker 2/jq cmd=%q: decision=%q reasonCode=%q cards=%d err=%v, want non-Tier-0 allow without card", cmd, out.decision, out.reasonCode, len(cards), err)
			}
		}

		// G-NEG-1 (/tmp redirect) asks 1 card preserving localized fallback copy without internal engineering jargon.
		enCtx := i18n.With(context.Background(), i18n.En)
		before := len(fh.interactions())
		// Full access lets it through without a card (#25228); TestPermissionTierGatewayLocalizedCardsAndDenials
		// checks the card in default mode.
		out, err := n.larkCheckOutcome(enCtx, testThread, cwd, `ol --help > /tmp/link`, ix)
		cards := fh.interactions()[before:]
		if err != nil || out.decision != "allow" || len(cards) != 0 {
			t.Fatalf("/tmp redirect: decision=%q err=%v cards=%d, want allow without card", out.decision, err, len(cards))
		}

		// Compound dynamic route segment hard-denies with 0 cards, localized copy, and 0 bytes of secret.
		before = len(fh.interactions())
		out, err = n.larkCheckOutcome(enCtx, testThread, cwd, `ol --help; ol POST /messages/PRIVATE_SECRET_BODY`, ix)
		if err != nil || out.decision != "deny" || out.reasonCode != reasonCodeCompoundWriteDeny || len(fh.interactions()) != before {
			t.Fatalf("compound dynamic route segment: decision=%q reasonCode=%q cards=%d err=%v, want compoundGateWriteDeny with 0 cards", out.decision, out.reasonCode, len(fh.interactions())-before, err)
		}
		if out.reason != i18n.T(i18n.En, "node-larkgate.gateway_deny_compound_write") {
			t.Fatalf("compound deny reason = %q, want localized %q", out.reason, i18n.T(i18n.En, "node-larkgate.gateway_deny_compound_write"))
		}
		if strings.Contains(out.reason, "PRIVATE_SECRET_BODY") {
			t.Fatalf("compound dynamic route segment deny reason leaked secret: %q", out.reason)
		}

		// G-NEG-10 (leading redirect + trailing compound write) hard-denies with 0 cards and localized reason.
		before = len(fh.interactions())
		out, err = n.larkCheckOutcome(enCtx, testThread, cwd, `ol --help > /tmp/x; ol POST /messages '{"text":"PRIVATE_SECRET_BODY"}'`, ix)
		if err != nil || out.decision != "deny" || out.reasonCode != reasonCodeCompoundWriteDeny || len(fh.interactions()) != before {
			t.Fatalf("G-NEG-10: decision=%q reasonCode=%q cards=%d err=%v, want compoundGateWriteDeny with 0 cards", out.decision, out.reasonCode, len(fh.interactions())-before, err)
		}
		if strings.Contains(out.reason, "PRIVATE_SECRET_BODY") {
			t.Fatalf("G-NEG-10 deny reason leaked payload: %q", out.reason)
		}

		// G-NEG-11 (leading redirect + trailing /proc/*/environ) hard-denies with 0 cards and localized credential reason.
		before = len(fh.interactions())
		out, err = n.larkCheckOutcome(enCtx, testThread, cwd, `ol --help > /tmp/x; cat /proc/1/environ`, ix)
		if err != nil || out.decision != "deny" || out.reasonCode != reasonCodeHardDenyProcEnviron || len(fh.interactions()) != before {
			t.Fatalf("G-NEG-11: decision=%q reasonCode=%q cards=%d err=%v, want hardDenyCredential with 0 cards", out.decision, out.reasonCode, len(fh.interactions())-before, err)
		}
		if out.reason != i18n.T(i18n.En, "node-larkgate.gateway_deny_credential") {
			t.Fatalf("G-NEG-11 deny reason = %q, want localized %q", out.reason, i18n.T(i18n.En, "node-larkgate.gateway_deny_credential"))
		}

		// G-NEG-12 (standalone confirm-rule write) asks 1 card preserving localized summary without engineering jargon.
		before = len(fh.interactions())
		// Full access lets the confirm-rule write through without a card (#25228).
		out, err = n.larkCheckOutcome(enCtx, testThread, cwd, `ol POST /messages '{"text":"hi"}'`, ix)
		cards = fh.interactions()[before:]
		if err != nil || out.decision != "allow" || len(cards) != 0 {
			t.Fatalf("G-NEG-12: decision=%q cards=%d err=%v, want allow without card", out.decision, len(cards), err)
		}
	})

	// Blocker 1: unified, non-contradictory contract across allow / confirm / deny rules
	// and all session boundaries (plan, default, inSpace, remote, guest, inbox, invalidated).
	t.Run("blocker1_unified_contract_allow_confirm_deny_and_session_boundaries", func(t *testing.T) {
		allowRule := proto.LarkRule{Method: "POST", Path: "/messages", Action: "allow"}
		const postCmd = `ol POST /messages '{"text":"PRIVATE_SECRET_BODY"}'`
		ix := proto.Interaction{SessionID: testThread, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute)}

		// 1. Explicit standalone allow rule in local bypass: gateway returns GATE_EXPLICIT_RULE_ALLOW
		// and larkgate returns allow (0 cards) — zero split between gateway and adapter.
		nAllow, fhAllow, cwdAllow := newGatewayAdapterTestNode(t, true, proto.ModeBypass, allowRule)
		out, err := nAllow.larkCheckOutcome(context.Background(), testThread, cwdAllow, postCmd, ix)
		if err != nil || out.decision != "allow" || out.reasonCode != reasonCodeExplicitRuleAllow || len(fhAllow.interactions()) != 0 {
			t.Fatalf("explicit standalone allow rule: decision=%q reasonCode=%q cards=%d err=%v, want allow with GATE_EXPLICIT_RULE_ALLOW", out.decision, out.reasonCode, len(fhAllow.interactions()), err)
		}

		// 2. Explicit allow rule in COMPOUND command: gateway denies as compoundGateWriteDeny (0 cards).
		out, err = nAllow.larkCheckOutcome(context.Background(), testThread, cwdAllow, `ol --help; `+postCmd, ix)
		if err != nil || out.decision != "deny" || out.reasonCode != reasonCodeCompoundWriteDeny || len(fhAllow.interactions()) != 0 {
			t.Fatalf("explicit allow rule in compound: decision=%q reasonCode=%q cards=%d err=%v, want compoundGateWriteDeny", out.decision, out.reasonCode, len(fhAllow.interactions()), err)
		}

		// 3. Explicit allow rule in ModePlan: gateway returns Tier2 and larkgate FORCES confirmation card!
		nPlan, fhPlan, cwdPlan := newGatewayAdapterTestNode(t, true, proto.ModePlan, allowRule)
		out, err = nPlan.larkCheckOutcome(context.Background(), testThread, cwdPlan, postCmd, ix)
		if err != nil || out.decision == "allow" || len(fhPlan.interactions()) != 1 {
			t.Fatalf("explicit allow rule in ModePlan: decision=%q cards=%d err=%v, want 1 forced Tier2 card", out.decision, len(fhPlan.interactions()), err)
		}
		for _, forbidden := range []string{"Trigger:", "Target:", "Rollback:", "GATE_"} {
			if strings.Contains(fhPlan.interactions()[0].Summary, forbidden) {
				t.Fatalf("ModePlan card summary leaked engineering metadata %q: %q", forbidden, fhPlan.interactions()[0].Summary)
			}
		}

		// 4. Explicit allow rule in InSpace: gateway returns Tier2 and larkgate FORCES confirmation card!
		nSpace, fhSpace, _ := newGatewayAdapterTestNode(t, true, proto.ModeBypass, allowRule)
		spaceDir := filepath.Join(nSpace.home, ".persona", "health")
		if err := os.MkdirAll(spaceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		out, err = nSpace.larkCheckOutcome(context.Background(), testThread, spaceDir, postCmd, ix)
		if err != nil || out.decision == "allow" || len(fhSpace.interactions()) != 1 {
			t.Fatalf("explicit allow rule in InSpace: decision=%q cards=%d err=%v, want 1 forced Tier2 card", out.decision, len(fhSpace.interactions()), err)
		}

		// 5. Explicit allow rule in Remote: gateway returns Tier2 and larkgate FORCES confirmation card!
		nRemote, fhRemote, cwdRemote := newGatewayAdapterTestNode(t, true, proto.ModeBypass, allowRule)
		nRemote.gates().markRemote(testThread)
		out, err = nRemote.larkCheckOutcome(context.Background(), testThread, cwdRemote, postCmd, ix)
		if err != nil || out.decision == "allow" || len(fhRemote.interactions()) != 1 {
			t.Fatalf("explicit allow rule in Remote: decision=%q cards=%d err=%v, want 1 forced Tier2 card", out.decision, len(fhRemote.interactions()), err)
		}

		// 6. Explicit allow rule in origin:inbox: gateway hard-denies as ruleDeny (0 cards)!
		nInbox, fhInbox, cwdInbox := newGatewayAdapterTestNode(t, true, proto.ModeBypass, allowRule)
		nInbox.procs[testThread].origin = originInbox
		out, err = nInbox.larkCheckOutcome(context.Background(), testThread, cwdInbox, postCmd, ix)
		if err != nil || out.decision != "deny" || out.reasonCode != reasonCodeRuleDenyInboxOutbound || len(fhInbox.interactions()) != 0 {
			t.Fatalf("explicit allow rule in Inbox: decision=%q reasonCode=%q cards=%d err=%v, want ruleDeny with 0 cards", out.decision, out.reasonCode, len(fhInbox.interactions()), err)
		}

		// 7. Explicit deny rule (`ol DELETE /tasks/42`): hard-denies with 0 cards.
		out, err = nAllow.larkCheckOutcome(context.Background(), testThread, cwdAllow, `ol DELETE /tasks/42`, ix)
		if err != nil || out.decision != "deny" || out.reasonCode != reasonCodeRuleDenyConfig || len(fhAllow.interactions()) != 0 {
			t.Fatalf("explicit deny rule: decision=%q reasonCode=%q cards=%d err=%v, want ruleDeny with 0 cards", out.decision, out.reasonCode, len(fhAllow.interactions()), err)
		}
	})

	t.Run("opt_in_never_relaxes_plan_default_space_remote_guest_inbox_or_invalidated", func(t *testing.T) {
		const cmd = `ol --help; ls`
		ix := proto.Interaction{SessionID: testThread, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute)}

		// ModeDefault
		nDef, fhDef, cwdDef := newGatewayAdapterTestNode(t, true, proto.ModeDefault)
		out, err := nDef.larkCheckOutcome(context.Background(), testThread, cwdDef, cmd, ix)
		if err != nil || out.decision == "allow" || len(fhDef.interactions()) != 1 {
			t.Fatalf("ModeDefault: decision=%q cards=%d err=%v, want 1 card", out.decision, len(fhDef.interactions()), err)
		}

		// ModePlan
		nPlan, fhPlan, cwdPlan := newGatewayAdapterTestNode(t, true, proto.ModePlan)
		out, err = nPlan.larkCheckOutcome(context.Background(), testThread, cwdPlan, cmd, ix)
		if err != nil || out.decision == "allow" || len(fhPlan.interactions()) != 1 {
			t.Fatalf("ModePlan: decision=%q cards=%d err=%v, want 1 card", out.decision, len(fhPlan.interactions()), err)
		}

		// InSpace
		nSpace, fhSpace, _ := newGatewayAdapterTestNode(t, true, proto.ModeBypass)
		spaceDir := filepath.Join(nSpace.home, ".persona", "health")
		if err := os.MkdirAll(spaceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		out, err = nSpace.larkCheckOutcome(context.Background(), testThread, spaceDir, cmd, ix)
		if err != nil || out.decision == "allow" || len(fhSpace.interactions()) != 1 {
			t.Fatalf("InSpace: decision=%q cards=%d err=%v, want 1 card", out.decision, len(fhSpace.interactions()), err)
		}

		// Remote
		nRemote, fhRemote, cwdRemote := newGatewayAdapterTestNode(t, true, proto.ModeBypass)
		nRemote.gates().markRemote(testThread)
		out, err = nRemote.larkCheckOutcome(context.Background(), testThread, cwdRemote, cmd, ix)
		if err != nil || out.decision == "allow" || len(fhRemote.interactions()) != 1 {
			t.Fatalf("Remote: decision=%q cards=%d err=%v, want 1 card", out.decision, len(fhRemote.interactions()), err)
		}

		// Invalidated cache fails closed
		nInv, fhInv, cwdInv := newGatewayAdapterTestNode(t, true, proto.ModeBypass)
		nInv.peer = nil
		if _, err := nInv.invalidateAssistantLark(context.Background(), buswire.None{}); err != nil {
			t.Fatal(err)
		}
		out, err = nInv.larkCheckOutcome(context.Background(), testThread, cwdInv, cmd, ix)
		if err != nil || out.decision != "deny" || len(fhInv.interactions()) != 0 {
			t.Fatalf("Invalidated: decision=%q cards=%d err=%v, want fail-closed deny with 0 cards", out.decision, len(fhInv.interactions()), err)
		}
	})
}

func TestPermissionTierGatewayConcurrentRace(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:                      "race-check",
		relaxCompoundReadOnlyGate: true,
		enforceOpGate:             true,
	})
	cfg := testGatewayConfig()
	n := codexTestNode(t)

	commands := []string{
		`ol --help; ls`,
		`ol --help > /tmp/link`,
		`ol --help; cat .env`,
		`bash -c'op read op://vault/item'`,
		`ol --help > /tmp/x; ol POST /messages '{"text":"PRIVATE_SECRET_BODY"}'`,
		`ol --help > /tmp/x; cat /proc/1/environ`,
		`which ol; ol --version 2>&1; find . -maxdepth 2 -name '*.md'`,
		`ol POST /messages '{"text":"PRIVATE_SECRET_BODY"}'`,
	}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			n.SetRelaxCompoundReadOnlyGate(idx%2 == 0)
			_ = n.RelaxCompoundReadOnlyGate()
			cmd := commands[idx%len(commands)]
			v := gw.evaluate(gatewayRequest{
				command:        cmd,
				toolName:       "Bash",
				permissionMode: proto.ModeBypass,
				config:         cfg,
				risk:           testGatewayRisk,
				enforceOpGate:  true,
			})
			if err := v.validate(); err != nil {
				t.Errorf("concurrent evaluate invalid verdict for %q: %v", cmd, err)
			}
			if strings.Contains(v.triggerSegment, "PRIVATE_SECRET_BODY") {
				t.Errorf("concurrent evaluate leaked payload for %q: %q", cmd, v.triggerSegment)
			}
		}(i)
	}
	wg.Wait()
}

func TestPermissionTierGatewayQuotedPayloadsAndOperators(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:                      "quoted-payload-operators",
		relaxCompoundReadOnlyGate: true,
		requireApprovalForWrites:  true,
		enforceOpGate:             true,
	})
	cfg := testGatewayConfig()
	baseReq := func(cmd string) gatewayRequest {
		return gatewayRequest{
			command:        cmd,
			toolName:       "Bash",
			permissionMode: proto.ModeBypass,
			config:         cfg,
			risk:           testGatewayRisk,
			enforceOpGate:  true,
		}
	}

	t.Run("standalone_writes_with_quoted_operators_or_newlines_stay_tier2", func(t *testing.T) {
		cases := []struct {
			name   string
			cmd    string
			secret string
		}{
			{
				name:   "ol_post_single_quoted_semicolon",
				cmd:    `ol POST /messages '{"text":"hello; SECRET_SEMI"}'`,
				secret: "SECRET_SEMI",
			},
			{
				name:   "ol_post_double_quoted_semicolon",
				cmd:    `ol POST /messages "{\"text\":\"hello; SECRET_DBL_SEMI\"}"`,
				secret: "SECRET_DBL_SEMI",
			},
			{
				name:   "ol_post_single_quoted_newline",
				cmd:    "ol POST /messages '{\"text\":\"line1\nSECRET_NL\"}'",
				secret: "SECRET_NL",
			},
			{
				name:   "ol_post_double_quoted_newline",
				cmd:    "ol POST /messages \"{\\\"text\\\":\\\"line1\nSECRET_DBL_NL\\\"}\"",
				secret: "SECRET_DBL_NL",
			},
			{
				name:   "ol_post_single_quoted_and_pipe",
				cmd:    `ol POST /messages '{"text":"a && b | c SECRET_PIPE"}'`,
				secret: "SECRET_PIPE",
			},
			{
				name:   "ol_post_double_quoted_and_pipe",
				cmd:    `ol POST /messages "{\"text\":\"a && b | c SECRET_DBL_PIPE\"}"`,
				secret: "SECRET_DBL_PIPE",
			},
			{
				name:   "ol_post_single_quoted_literal_subst_and_backtick",
				cmd:    `ol POST /messages '{"text":"$(literal) ` + "`tick`" + ` SECRET_LIT"}'`,
				secret: "SECRET_LIT",
			},
			{
				name:   "ol_post_quoted_op_and_curl_flag_text",
				cmd:    "ol POST /messages '{\"text\":\"status: ok; op done\nuse -v flag SECRET_OP_FLAG\"}'",
				secret: "SECRET_OP_FLAG",
			},
			{
				name:   "lark_cli_send_single_quoted_operators",
				cmd:    `lark-cli im +messages-send --chat-id oc_1 --text 'hello; a && b | c SECRET_CLI_OPS'`,
				secret: "SECRET_CLI_OPS",
			},
			{
				name:   "lark_cli_send_single_quoted_newline",
				cmd:    "lark-cli im +messages-send --chat-id oc_1 --text 'line1\nline2 SECRET_CLI_NL'",
				secret: "SECRET_CLI_NL",
			},
			{
				name:   "lark_cli_send_double_quoted_operators_and_op",
				cmd:    "lark-cli im +messages-send --chat-id oc_1 --text \"a && b | c\nop note SECRET_CLI_DBL\"",
				secret: "SECRET_CLI_DBL",
			},
			{
				name:   "standalone_env_S_ol_post_with_quoted_semicolon",
				cmd:    `env -S ol POST /messages '{"text":"a; b SECRET_ENV_S"}'`,
				secret: "SECRET_ENV_S",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				v := gw.evaluate(baseReq(tc.cmd))
				assertValidVerdict(t, v)
				if v.tier != tier2OwnerApproval || v.decision != "ask" || !v.overridable {
					t.Fatalf("cmd=%q: got tier=%s decision=%q overridable=%v reasonCode=%q, want tier2 ask (overridable)", tc.cmd, v.tier, v.decision, v.overridable, v.reasonCode)
				}
				if v.reasonCode != reasonCodeStandaloneWriteApproval {
					t.Fatalf("cmd=%q: reasonCode=%q, want %q", tc.cmd, v.reasonCode, reasonCodeStandaloneWriteApproval)
				}
				if v.rollbackHint != rollbackHintIrreversibleManualComp {
					t.Fatalf("cmd=%q: rollbackHint=%q, want %q", tc.cmd, v.rollbackHint, rollbackHintIrreversibleManualComp)
				}
				for field, val := range map[string]string{
					"humanReason":    v.humanReason,
					"triggerSegment": v.triggerSegment,
					"targetResource": v.targetResource,
					"denyReasonEn":   formatLocalizedGatewayDenyReason(i18n.En, v),
					"denyReasonZh":   formatLocalizedGatewayDenyReason(i18n.ZhHans, v),
					"denyReasonJa":   formatLocalizedGatewayDenyReason(i18n.Ja, v),
				} {
					if strings.Contains(val, tc.secret) {
						t.Fatalf("cmd=%q leaked %q in %s: %q", tc.cmd, tc.secret, field, val)
					}
				}
			})
		}
	})

	t.Run("standalone_explicit_allow_with_quoted_operators_stays_tier1", func(t *testing.T) {
		gwAllow := newPermissionTierGateway(policyProfile{
			name:                              "explicit-allow-quoted",
			relaxCompoundReadOnlyGate:         true,
			honorExplicitStandaloneAllowRules: true,
			enforceOpGate:                     true,
		})
		cfgAllow := testGatewayConfig(proto.LarkRule{Method: "POST", Path: "/messages", Action: "allow"})
		req := gatewayRequest{
			command:        `ol POST /messages '{"text":"hello; world && a | b"}'`,
			toolName:       "Bash",
			permissionMode: proto.ModeBypass,
			config:         cfgAllow,
			risk:           testGatewayRisk,
			enforceOpGate:  true,
		}
		v := gwAllow.evaluate(req)
		assertValidVerdict(t, v)
		if v.tier != tier1Reversible || v.decision != "allow" || v.reasonCode != reasonCodeExplicitRuleAllow {
			t.Fatalf("explicit standalone allow with quoted operators: got %+v, want tier1 GATE_EXPLICIT_RULE_ALLOW", v)
		}
	})

	t.Run("quoted_op_and_http_text_never_false_hard_deny", func(t *testing.T) {
		for _, cmd := range []string{
			`echo "a; op b"`,
			"git commit -m \"fix bug\nop note here\"",
			`echo "foo (op bar)"`,
			`echo "example: curl http://127.0.0.1:18000/agent/v1/me"`,
			`bash -c 'echo "a; op b"'`,
			"cat <<'EOF'\nline1\nop note\nEOF",
		} {
			v := gw.evaluate(baseReq(cmd))
			assertValidVerdict(t, v)
			if v.tier != tier2OwnerApproval || v.decision != "ask" || !v.overridable {
				t.Fatalf("cmd=%q: got tier=%s decision=%q reasonCode=%q, want tier2 ask (never false hard deny)", cmd, v.tier, v.decision, v.reasonCode)
			}
		}
	})

	t.Run("real_compound_writes_remain_compound_gate_write_deny", func(t *testing.T) {
		for _, cmd := range []string{
			"ol --help\nol POST /messages '{}'",
			`ol --help; ol POST /messages '{}'`,
			`ol --help && ol POST /messages '{}'`,
			`ol --help > /tmp/x; ol POST /messages '{}'`,
			`bash -c'ol --help; ol POST /messages {}'`,
			`ol POST /messages "$(echo hi)"`,
			`ol --help "unclosed; ol POST /messages '{}'`,
			`echo 'ol POST /messages {}' | sh`,
			"bash <<'EOF'\nol POST /messages '{}'\nEOF",
			`ol --help | xargs -I{} ol POST /messages '{}'`,
			`env -S ol POST /messages '{}' && echo done`,
			`env -S 'ol POST' /messages '{}' && echo done`,
			`env --split-string=ol POST /messages '{}' && echo done`,
			`env -Sol POST /messages '{}' && echo done`,
			`env -S 'FOO=1 ol POST' /messages '{}' && echo done`,
		} {
			v := gw.evaluate(baseReq(cmd))
			assertValidVerdict(t, v)
			if v.tier != tierDeny || v.decision != "deny" || v.overridable || v.denyClass != compoundGateWriteDeny || v.reasonCode != reasonCodeCompoundWriteDeny {
				t.Fatalf("cmd=%q: got tier=%s denyClass=%q reasonCode=%q overridable=%v, want compoundGateWriteDeny", cmd, v.tier, v.denyClass, v.reasonCode, v.overridable)
			}
		}
	})

	t.Run("p1_credential_hard_denies_remain_intact_across_wrappers_and_unparsed", func(t *testing.T) {
		cases := []struct {
			cmd            string
			wantReasonCode string
		}{
			{`env FOO=1 op read op://vault/item`, reasonCodeHardDenyOpSecret},
			{`command op read op://vault/item`, reasonCodeHardDenyOpSecret},
			{`sudo op read op://vault/item`, reasonCodeHardDenyOpSecret},
			{`timeout -s KILL 5 op read op://vault/item`, reasonCodeHardDenyOpSecret},
			{`echo x | xargs -I{} op read {}`, reasonCodeHardDenyOpSecret},
			{`echo 'op read op://vault/item' | sh`, reasonCodeHardDenyOpSecret},
			{"bash <<'EOF'\nop read op://vault/item\nEOF", reasonCodeHardDenyOpSecret},
			{`ol --help "unclosed; op read op://vault/item`, reasonCodeHardDenyOpSecret},
			{`ol --help; cat /proc/1/environ`, reasonCodeHardDenyProcEnviron},
			{`ol --help; cat ~/.lark-cli/config`, reasonCodeHardDenyCLIConfig},
			{`env FOO=1 ol -v GET /me`, reasonCodeHardDenyCurlLeakFlag},
			{`env FOO=1 curl http://127.0.0.1:18000/agent/v1/me`, reasonCodeHardDenyDirectAPI},
			{`env -S 'op read' op://v/i`, reasonCodeHardDenyOpSecret},
			{`env -S op read op://v/i`, reasonCodeHardDenyOpSecret},
			{`env --split-string='op read' op://v/i`, reasonCodeHardDenyOpSecret},
			{`env -S 'bash -c' 'op read op://v/i'`, reasonCodeHardDenyOpSecret},
			{`env -S 'ol -v' GET /me`, reasonCodeHardDenyCurlLeakFlag},
		}
		for _, tc := range cases {
			v := gw.evaluate(baseReq(tc.cmd))
			assertValidVerdict(t, v)
			if v.tier != tierDeny || v.decision != "deny" || v.overridable || v.denyClass != hardDenyCredential || v.reasonCode != tc.wantReasonCode {
				t.Fatalf("cmd=%q: got tier=%s denyClass=%q reasonCode=%q overridable=%v, want hardDenyCredential/%s", tc.cmd, v.tier, v.denyClass, v.reasonCode, v.overridable, tc.wantReasonCode)
			}
		}
	})

	t.Run("larkgate_adapter_opt_in_routes_quoted_operator_writes_to_localized_card", func(t *testing.T) {
		// Default mode: Full access would let these writes through without a card (#25228).
		n, fh, cwd := newGatewayAdapterTestNode(t, true, proto.ModeDefault)
		ix := proto.Interaction{SessionID: testThread, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute)}
		enCtx := i18n.With(context.Background(), i18n.En)

		for _, tc := range []struct {
			name string
			cmd  string
		}{
			{
				name: "semicolon_single_quoted",
				cmd:  `ol POST /messages '{"text":"hello; world"}'`,
			},
			{
				name: "newline_single_quoted",
				cmd:  "ol POST /messages '{\"text\":\"line1\nline2\"}'",
			},
			{
				name: "and_pipe_single_quoted",
				cmd:  `ol POST /messages '{"text":"a && b | c"}'`,
			},
			{
				name: "and_pipe_double_quoted",
				cmd:  `ol POST /messages "{\"text\":\"a && b | c\"}"`,
			},
			{
				name: "op_and_flag_text_in_payload",
				cmd:  "ol POST /messages '{\"text\":\"ok; op done\n-v flag\"}'",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := len(fh.interactions())
				out, err := n.larkCheckOutcome(enCtx, testThread, cwd, tc.cmd, ix)
				cards := fh.interactions()[before:]
				if err != nil || len(cards) != 1 {
					t.Fatalf("%s: decision=%q reasonCode=%q cards=%d err=%v, want 1 approval card (not hard deny)", tc.name, out.decision, out.reasonCode, len(cards), err)
				}
				if out.reasonCode == reasonCodeCompoundWriteDeny {
					t.Fatalf("%s: unexpectedly hard-denied as compoundGateWriteDeny", tc.name)
				}
				if strings.TrimSpace(cards[0].Summary) == "" {
					t.Fatalf("%s: card summary must not be empty", tc.name)
				}
				for _, forbidden := range []string{"Trigger:", "Target:", "Rollback:", "GATE_"} {
					if strings.Contains(cards[0].Summary, forbidden) {
						t.Fatalf("%s: card summary leaked engineering metadata %q: %q", tc.name, forbidden, cards[0].Summary)
					}
				}
			})
		}

		// Real newline-separated compound write STILL hard-denies with 0 cards, localized copy, and 0 bytes leaked.
		before := len(fh.interactions())
		out, err := n.larkCheckOutcome(enCtx, testThread, cwd, "ol --help\nol POST /messages '{\"text\":\"SECRET_ADAPTER_COMP\"}'", ix)
		if err != nil || out.decision != "deny" || out.reasonCode != reasonCodeCompoundWriteDeny || len(fh.interactions()) != before {
			t.Fatalf("real newline compound write: decision=%q reasonCode=%q cards=%d err=%v, want compoundGateWriteDeny with 0 cards", out.decision, out.reasonCode, len(fh.interactions())-before, err)
		}
		if out.reason != i18n.T(i18n.En, "node-larkgate.gateway_deny_compound_write") {
			t.Fatalf("real newline compound write reason = %q, want localized %q", out.reason, i18n.T(i18n.En, "node-larkgate.gateway_deny_compound_write"))
		}
		if strings.Contains(out.reason, "SECRET_ADAPTER_COMP") {
			t.Fatalf("real newline compound write leaked payload: %q", out.reason)
		}
	})
}

func TestPermissionTierGatewayLocalizedCardsAndDenials(t *testing.T) {
	// Default mode: the cards are the point, and Full access would let their commands through (#25228).
	n, fh, cwd := newGatewayAdapterTestNode(t, true, proto.ModeDefault)
	ix := proto.Interaction{SessionID: testThread, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute)}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			ctx := i18n.With(context.Background(), lang)

			// 1. Credential hard deny returns localized plain-language message with zero engineering metadata.
			before := len(fh.interactions())
			out, err := n.larkCheckOutcome(ctx, testThread, cwd, `ol --help; cat /proc/1/environ`, ix)
			if err != nil || out.decision != "deny" || len(fh.interactions()) != before {
				t.Fatalf("credential deny (%s): decision=%q cards=%d err=%v", lang, out.decision, len(fh.interactions())-before, err)
			}
			wantCred := i18n.T(lang, "node-larkgate.gateway_deny_credential")
			if out.reason != wantCred || strings.Contains(out.reason, "node-larkgate.") {
				t.Fatalf("credential deny (%s): reason=%q, want %q", lang, out.reason, wantCred)
			}

			// 2. Explicit rule deny returns localized plain-language message.
			before = len(fh.interactions())
			out, err = n.larkCheckOutcome(ctx, testThread, cwd, `ol DELETE /tasks/42`, ix)
			if err != nil || out.decision != "deny" || len(fh.interactions()) != before {
				t.Fatalf("rule deny (%s): decision=%q cards=%d err=%v", lang, out.decision, len(fh.interactions())-before, err)
			}
			wantRule := i18n.T(lang, "node-larkgate.gateway_deny_rule")
			if out.reason != wantRule || strings.Contains(out.reason, "node-larkgate.") {
				t.Fatalf("rule deny (%s): reason=%q, want %q", lang, out.reason, wantRule)
			}

			// 3. Compound write deny returns localized plain-language message without leaking payload.
			before = len(fh.interactions())
			out, err = n.larkCheckOutcome(ctx, testThread, cwd, `ol --help; ol POST /messages '{"text":"SECRET_I18N_LEAK"}'`, ix)
			if err != nil || out.decision != "deny" || len(fh.interactions()) != before {
				t.Fatalf("compound deny (%s): decision=%q cards=%d err=%v", lang, out.decision, len(fh.interactions())-before, err)
			}
			wantComp := i18n.T(lang, "node-larkgate.gateway_deny_compound_write")
			if out.reason != wantComp || strings.Contains(out.reason, "SECRET_I18N_LEAK") {
				t.Fatalf("compound deny (%s): reason=%q, want %q", lang, out.reason, wantComp)
			}

			// 4. Redirect approval card preserves localized fallback summary (never overwritten with engineering metadata).
			before = len(fh.interactions())
			out, err = n.larkCheckOutcome(ctx, testThread, cwd, `ol --help > /tmp/out`, ix)
			cards := fh.interactions()[before:]
			if err != nil || out.decision != "deny" || len(cards) != 1 {
				t.Fatalf("redirect card (%s): decision=%q cards=%d err=%v", lang, out.decision, len(cards), err)
			}
			wantLead := i18n.T(lang, "node-larkgate.command_unknown")
			wantScriptLead := i18n.T(lang, "node-larkgate.script_unknown")
			if !strings.HasPrefix(cards[0].Summary, wantLead+"\n") && !strings.HasPrefix(cards[0].Summary, wantScriptLead+"\n") {
				t.Fatalf("redirect card (%s) lost localized lead: %q", lang, cards[0].Summary)
			}
			for _, forbidden := range []string{"Trigger:", "Target:", "Rollback:", "GATE_"} {
				if strings.Contains(cards[0].Summary, forbidden) {
					t.Fatalf("redirect card (%s) exposed engineering metadata %q: %q", lang, forbidden, cards[0].Summary)
				}
			}

			// 5. Standalone write card preserves larkSummaryWithContext without engineering metadata.
			before = len(fh.interactions())
			out, err = n.larkCheckOutcome(ctx, testThread, cwd, `ol POST /messages '{"text":"hello; world"}'`, ix)
			cards = fh.interactions()[before:]
			if err != nil || out.decision != "deny" || len(cards) != 1 {
				t.Fatalf("standalone card (%s): decision=%q cards=%d err=%v", lang, out.decision, len(cards), err)
			}
			for _, forbidden := range []string{"Trigger:", "Target:", "Rollback:", "GATE_"} {
				if strings.Contains(cards[0].Summary, forbidden) {
					t.Fatalf("standalone card (%s) exposed engineering metadata %q: %q", lang, forbidden, cards[0].Summary)
				}
			}
		})
	}
}

func TestPermissionTierGatewayReadOnlyFilterFalsePositives(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:                      "readonly-filter-fp",
		relaxCompoundReadOnlyGate: true,
		requireApprovalForWrites:  true,
		enforceOpGate:             true,
	})
	cfg := testGatewayConfig()
	eval := func(cmd string) gatewayVerdict {
		return gw.evaluate(gatewayRequest{
			command:        cmd,
			toolName:       "Bash",
			permissionMode: proto.ModeBypass,
			config:         cfg,
			risk:           testGatewayRisk,
			enforceOpGate:  true,
		})
	}

	// Harmless everyday piped read-only filters must be proven Tier 0 without prompting.
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"jq_field_error", `ol GET /me | jq .error`},
		{"jq_nested_error", `ol GET /me | jq .data.error`},
		{"jq_nested_env", `ol GET /me | jq .data.env`},
		{"jq_nested_input", `ol GET /me | jq .data.input`},
		{"jq_pipe_debug_field", `ol GET /me | jq '.items[] | .debug'`},
		{"jq_pipe_stderr_length", `ol GET /me | jq -r '.data.stderr | length'`},
		{"grep_attached_A", `ol --help | grep -A2 usage`},
		{"grep_attached_B_C", `ol --help | grep -B1 -C2 usage`},
		{"grep_bundled_m_iA", `ol --help | grep -m5 -iA2 usage`},
		{"grep_attached_e", `ol --help | grep -eusage`},
		{"grep_bundled_ie", `ol --help | grep -ieusage`},
		{"grep_long_inline_context_max", `ol --help | grep --after-context=2 --max-count=5 usage`},
		{"grep_long_separate_and_regexp", `ol --help | grep --before-context 1 --context 2 --regexp=usage`},
		{"grep_long_regexp_separate", `ol --help | grep --regexp usage`},
		{"head_long_lines_inline", `ol --help | head --lines=20`},
		{"head_long_lines_separate", `ol --help | head --lines 20`},
		{"tail_long_lines_plus", `ol --help | tail --lines=+2`},
		{"tail_long_bytes_inline", `ol --help | tail --bytes=64`},
		{"head_long_bytes_separate", `ol --help | head --bytes 64`},
	} {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			v := eval(tc.cmd)
			assertValidVerdict(t, v)
			if v.tier != tier0ReadOnly || v.decision != "allow" {
				t.Fatalf("cmd=%q: got tier=%v decision=%q reason=%q, want tier0ReadOnly/allow", tc.cmd, v.tier, v.decision, v.humanReason)
			}
		})
	}

	// Unsafe jq builtins, file operands, recursive/file grep flags, and tail follow stay rejected from Tier 0.
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"jq_bare_env", `ol GET /me | jq env`},
		{"jq_piped_env", `ol GET /me | jq '. | env'`},
		{"jq_piped_error_builtin", `ol GET /me | jq '. | error'`},
		{"jq_piped_debug_builtin", `ol GET /me | jq '. | debug'`},
		{"jq_piped_input_builtin", `ol GET /me | jq '. | input'`},
		{"jq_recursive_descent", `ol GET /me | jq '..'`},
		{"grep_bundled_rf", `ol --help | grep -rf /etc/passwd`},
		{"grep_bundled_if", `ol --help | grep -if /etc/passwd`},
		{"grep_attached_A_file_operand", `ol --help | grep -A2 foo /etc/passwd`},
		{"grep_attached_e_file_operand", `ol --help | grep -efoo /etc/passwd`},
		{"grep_long_regexp_file_operand", `ol --help | grep --regexp=foo /etc/passwd`},
		{"grep_long_bad_count", `ol --help | grep --after-context=abc foo`},
		{"grep_attached_bad_count", `ol --help | grep -Aabc foo`},
		{"grep_dangling_e", `ol --help | grep -ie`},
		{"head_long_lines_file_operand", `ol --help | head --lines=20 /etc/passwd`},
		{"tail_long_lines_follow", `ol --help | tail --lines=20 --follow`},
		{"head_long_lines_missing_val", `ol --help | head --lines`},
	} {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			v := eval(tc.cmd)
			assertValidVerdict(t, v)
			if v.tier != tier2OwnerApproval || v.decision != "ask" {
				t.Fatalf("cmd=%q: got tier=%v decision=%q, want tier2OwnerApproval/ask", tc.cmd, v.tier, v.decision)
			}
		})
	}
}

func TestPermissionTierGatewayCommandLookupFlags(t *testing.T) {
	gw := newPermissionTierGateway(policyProfile{
		name:                      "command-lookup-fp",
		relaxCompoundReadOnlyGate: true,
		requireApprovalForWrites:  true,
		enforceOpGate:             true,
	})
	cfg := testGatewayConfig()
	eval := func(cmd string) gatewayVerdict {
		return gw.evaluate(gatewayRequest{
			command:        cmd,
			toolName:       "Bash",
			permissionMode: proto.ModeBypass,
			config:         cfg,
			risk:           testGatewayRisk,
			enforceOpGate:  true,
		})
	}

	for _, cmd := range []string{
		`command -V ol`,
		`command -p -v ol`,
		`command -pv ol`,
		`command -pV ol`,
		`command -vp ol`,
		`command -v -p ol`,
		`command -v -- ol`,
		`command -pv op`,
		`command -p -v op`,
		`command -pv lark-cli`,
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			v := eval(cmd)
			assertValidVerdict(t, v)
			if v.tier != tier0ReadOnly || v.decision != "allow" {
				t.Fatalf("cmd=%q: got tier=%v decision=%q reason=%q, want tier0ReadOnly/allow", cmd, v.tier, v.decision, v.humanReason)
			}
		})
	}

	for _, tc := range []struct {
		cmd          string
		wantTier     permissionTier
		wantDecision string
	}{
		{`command -p op read op://vault/item/field`, tierDeny, "deny"},
		{`command -x -v op`, tierDeny, "deny"},
		{`command -p ol POST /messages '{"text":"hi"}'`, tier2OwnerApproval, "ask"},
		{`command -p ol --help`, tier2OwnerApproval, "ask"},
		{`command -- -v ol`, tier2OwnerApproval, "ask"},
	} {
		t.Run("reject/"+tc.cmd, func(t *testing.T) {
			v := eval(tc.cmd)
			assertValidVerdict(t, v)
			if v.tier != tc.wantTier || v.decision != tc.wantDecision {
				t.Fatalf("cmd=%q: got tier=%v decision=%q, want %v/%q", tc.cmd, v.tier, v.decision, tc.wantTier, tc.wantDecision)
			}
		})
	}
}
