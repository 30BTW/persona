package larkgate

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestPerlSubstitutionRejectsSubscriptCodeExecutionAndPostOperandFlags(t *testing.T) {
	gates := []proto.CommandGate{{Command: "ol", Script: "example/scripts/ol.sh", Title: "Example"}}
	noRisk := func([]string) string { return "" }

	rejected := []struct {
		name string
		args []string
	}{
		{name: "array_subscript_in_replacement", args: []string{"-pe", `s/a/$x[system("id")]/`, "file.txt"}},
		{name: "hash_subscript_in_replacement", args: []string{"-pe", `s/a/$x{system("id")}/`, "file.txt"}},
		{name: "array_slice_in_replacement", args: []string{"-pe", `s/a/@x[system("id")]/`, "file.txt"}},
		{name: "hash_slice_in_replacement", args: []string{"-pe", `s/a/@x{system("id")}/`, "file.txt"}},
		{name: "array_subscript_in_pattern", args: []string{"-pe", `s/$x[system("id")]/b/`, "file.txt"}},
		{name: "named_capture_hash_subscript", args: []string{"-pe", `s/a/$+{system("id")}/`, "file.txt"}},
		{name: "errno_hash_subscript", args: []string{"-pe", `s/a/$!{system("id")}/`, "file.txt"}},
		{name: "arrow_array_deref", args: []string{"-pe", `s/a/$x->[system("id")]/`, "file.txt"}},
		{name: "arrow_hash_deref", args: []string{"-pe", `s/a/$x->{system("id")}/`, "file.txt"}},
		{name: "package_qualified_subscript", args: []string{"-pe", `s/a/$main::x[system("id")]/`, "file.txt"}},
		{name: "legacy_package_apostrophe_subscript", args: []string{"-pe", `s/a/$main'x[system("id")]/`, "file.txt"}},
		{name: "legacy_postponed_code_regex", args: []string{"-pe", `s/(?p{system("id")})/b/`, "file.txt"}},
		{name: "post_operand_dash_i_pipe", args: []string{"-pe", `s/a/b/`, "file.txt", `-i;id|`}},
		{name: "post_operand_dash_i_redirect", args: []string{"-pe", `s/a/b/`, "file.txt", `-i>out.txt`}},
		{name: "post_operand_flag_after_file", args: []string{"-pe", `s/a/b/`, "file.txt", `-i.bak`}},
		{name: "pre_operand_dash_i_with_pipe", args: []string{"-i|id|", "-pe", `s/a/b/`, "file.txt"}},
	}

	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if PerlSubstitution(tc.args) {
				t.Fatalf("PerlSubstitution(%q) = true, want false", tc.args)
			}
		})
	}

	allowed := []struct {
		name string
		args []string
	}{
		{name: "plain_substitution", args: []string{"-pe", `s/foo/bar/g`, "file.txt"}},
		{name: "inplace_backup_before_file", args: []string{"-i.bak", "-pe", `s/foo/bar/g`, "file.txt"}},
		{name: "end_of_line_dollar_anchor", args: []string{"-pe", `s/foo$/bar/`, "file.txt"}},
		{name: "literal_brackets_no_sigil", args: []string{"-pe", `s/foo/[bar]/`, "file.txt"}},
		{name: "capture_var_before_bracket", args: []string{"-pe", `s/(foo)/$1[ok]/`, "file.txt"}},
		{name: "escaped_sigil_before_bracket", args: []string{"-pe", `s/foo/\$x[0]/`, "file.txt"}},
	}

	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if !PerlSubstitution(tc.args) {
				t.Fatalf("PerlSubstitution(%q) = false, want true", tc.args)
			}
		})
	}

	t.Run("end_to_end_perl_subscript_lark_cli_exec_gated", func(t *testing.T) {
		cmd := `perl -pe 's/a/$x[system("lark-cli im +messages-send")]/' file.txt`
		v := ClassifyLarkAt(cmd, gates, "/tmp", noRisk, nil, 0, false, true, LarkDownloadOpts{})
		if !v.Unknown {
			t.Fatalf("ClassifyLarkAt must fail closed on Perl subscript execution, got %+v", v)
		}
	})
}

func TestSelfContainedCodeRejectsParenlessAndDynamicInterpreterEscapes(t *testing.T) {
	gates := []proto.CommandGate{{Command: "ol", Script: "example/scripts/ol.sh", Title: "Example"}}
	noRisk := func([]string) string { return "" }

	rejected := []struct {
		name  string
		words []string
	}{
		{name: "ruby_parenless_system", words: []string{"ruby", "-e", `system "id"`}},
		{name: "ruby_parenless_system_var", words: []string{"ruby", "-e", `cmd = "id"; system cmd`}},
		{name: "ruby_parenless_exec", words: []string{"ruby", "-e", `exec "id"`}},
		{name: "ruby_parenless_spawn", words: []string{"ruby", "-e", `spawn "id"`}},
		{name: "ruby_parenless_eval", words: []string{"ruby", "-e", `eval "1"`}},
		{name: "ruby_parenless_require", words: []string{"ruby", "-e", `require "open3"`}},
		{name: "ruby_parenless_io_popen", words: []string{"ruby", "-e", `IO.popen ["id"]`}},
		{name: "ruby_parenless_open_pipe", words: []string{"ruby", "-e", `open "|id"`}},
		{name: "ruby_percent_x_bang", words: []string{"ruby", "-e", `puts %x!id!`}},
		{name: "ruby_percent_x_slash", words: []string{"ruby", "-e", `puts %x/id/`}},
		{name: "ruby_percent_x_pipe", words: []string{"ruby", "-e", `puts %x|id|`}},
		{name: "ruby_kernel_send", words: []string{"ruby", "-e", `Kernel.send(:sys.to_s + "tem", "id")`}},
		{name: "ruby_parenless_send_symbol", words: []string{"ruby", "-e", `send :system, "id"`}},
		{name: "ruby_string_interpolation_system", words: []string{"ruby", "-e", `puts "#{system 'id'}"`}},
		{name: "ruby_regex_interpolation_system", words: []string{"ruby", "-ne", `puts $_ if /#{system 'id'}/`}},
		{name: "ruby_interp_comment_brace_desync", words: []string{"ruby", "-e", "puts \"#{ 1 # }\n system 'id' }\""}},
		{name: "ruby_interp_regex_brace_desync", words: []string{"ruby", "-e", `puts "#{ /}/; system 'id' }"`}},
		{name: "ruby_bare_fork_block", words: []string{"ruby", "-e", `fork { puts 1 }`}},
		{name: "perl_parenless_system", words: []string{"perl", "-e", `system "id"`}},
		{name: "perl_system_qw", words: []string{"perl", "-e", `system qw(id)`}},
		{name: "perl_system_indirect_block", words: []string{"perl", "-e", `system { "/bin/sh" } "sh"`}},
		{name: "perl_parenless_exec", words: []string{"perl", "-e", `exec "id"`}},
		{name: "perl_parenless_eval", words: []string{"perl", "-e", `eval "1"`}},
		{name: "perl_bare_eval_stdin", words: []string{"perl", "-ne", `eval`}},
		{name: "perl_block_eval_not_hash_key", words: []string{"perl", "-ne", `if (1) { eval }`}},
		{name: "perl_bare_block_after_if_eval", words: []string{"perl", "-ne", `if (1) { print 1 } { eval }`}},
		{name: "perl_parenless_open_pipe", words: []string{"perl", "-e", `open my $fh, "|-", "id"`}},
		{name: "perl_parenless_do_file", words: []string{"perl", "-e", `do "/tmp/evil.pl"`}},
		{name: "perl_do_block_with_system", words: []string{"perl", "-e", `do { system "id" }`}},
		{name: "perl_use_module", words: []string{"perl", "-e", `use IPC::Open2;`}},
		{name: "perl_subscript_code_in_subst", words: []string{"perl", "-ne", `s/a/$x[system "id"]/`}},
		{name: "perl_spaced_subst_eval_flag", words: []string{"perl", "-ne", `s /(.+)/$1/e`}},
		{name: "perl_subst_eval_flag", words: []string{"perl", "-ne", `s/(.+)/$1/e`}},
		{name: "perl_interpolated_string_subscript", words: []string{"perl", "-e", `print "$x[system 'id']"`}},
		{name: "perl_interpolated_capture_arrow_deref", words: []string{"perl", "-e", `print "$1->[system 'id']"`}},
		{name: "perl_interpolated_string_deref", words: []string{"perl", "-e", `print "@{[system 'id']}"`}},
		{name: "perl_interpolated_string_scalar_deref", words: []string{"perl", "-e", `print "${\\system 'id'}"`}},
		{name: "perl_regex_code_assertion", words: []string{"perl", "-ne", `print if /(?{system "id"})/`}},
		{name: "perl_single_quote_match_code_assertion", words: []string{"perl", "-ne", `print if m'(?{system "id"})'`}},
		{name: "perl_array_subscript_eval_bareword", words: []string{"perl", "-ne", `print $F[eval]`}},
		{name: "perl_hash_subscript_plus_fork", words: []string{"perl", "-ne", `print $h{+fork}`}},
		{name: "perl_division_comment_desync", words: []string{"perl", "-e", `print 1 / 2; # /`}},
		{name: "node_new_function", words: []string{"node", "-e", `new Function("return 1")()`}},
		{name: "node_bare_function_ctor", words: []string{"node", "-e", `Function("return 1")()`}},
		{name: "node_get_builtin_module", words: []string{"node", "-e", `process.getBuiltinModule("child_"+"process")`}},
		{name: "node_dotted_module_require", words: []string{"node", "-e", `module.require("fs")`}},
		{name: "node_process_binding", words: []string{"node", "-e", `process.binding("spawn_sync")`}},
		{name: "node_global_this_bracket", words: []string{"node", "-e", `globalThis["ev"+"al"]("1")`}},
		{name: "node_vm_run", words: []string{"node", "-e", `vm.runInNewContext("1")`}},
		{name: "node_new_worker", words: []string{"node", "-e", `new Worker("./x.js")`}},
		{name: "node_unicode_escape_ident", words: []string{"node", "-e", `ev\u0061l("1")`}},
		{name: "node_line_sep_comment_escape", words: []string{"node", "-e", "// c\u2028eval('1')"}},
		{name: "node_tagged_template_function", words: []string{"node", "-e", "Function`return 1`()"}},
		{name: "lua_parenless_os_execute", words: []string{"lua", "-e", `os.execute "id"`}},
		{name: "lua_bracket_os_execute", words: []string{"lua", "-e", `os["execute"]("id")`}},
		{name: "lua_parenless_io_popen", words: []string{"lua", "-e", `io.popen "id"`}},
		{name: "lua_dofile", words: []string{"lua", "-e", `dofile "/tmp/x.lua"`}},
		{name: "lua_load_string", words: []string{"lua", "-e", `load "return 1"()`}},
		{name: "lua_load_long_bracket", words: []string{"lua", "-e", `load [[return 1]]()`}},
		{name: "lua_global_table_os", words: []string{"lua", "-e", `_G["os"]["execute"]("id")`}},
		{name: "php_shell_exec", words: []string{"php", "-e", `shell_exec("id");`}},
		{name: "php_double_quote_complex_interp", words: []string{"php", "-e", `echo "{${system('id')}}";`}},
	}

	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if SelfContainedCode(tc.words) {
				t.Fatalf("SelfContainedCode(%q) = true, want false", tc.words)
			}
		})
	}

	pipelines := []struct {
		name string
		cmd  string
	}{
		{
			name: "ruby_parenless_system_split_lark_cli",
			cmd:  `lark-cli sheets +cells-get --range A1 | ruby -e 'system "lark-" + "cli", "im", "+messages-send"'`,
		},
		{
			name: "ruby_percent_x_bang_split_lark_cli",
			cmd:  `lark-cli sheets +cells-get --range A1 | ruby -e 'puts %x!id!'`,
		},
		{
			name: "perl_parenless_system_split_lark_cli",
			cmd:  `lark-cli sheets +cells-get --range A1 | perl -e 'system "lark-" . "cli", "im", "+messages-send"'`,
		},
		{
			name: "node_get_builtin_module_split_lark_cli",
			cmd:  `lark-cli sheets +cells-get --range A1 | node -e 'process.getBuiltinModule("child_"+"process")["sp"+"awnSync"]("lark-"+"cli", ["im", "+messages-send"])'`,
		},
		{
			name: "node_new_function_pipeline",
			cmd:  `lark-cli sheets +cells-get --range A1 | node -e 'new Function("return 1")()'`,
		},
	}

	for _, tc := range pipelines {
		t.Run("e2e/"+tc.name, func(t *testing.T) {
			v := ClassifyLarkAt(tc.cmd, gates, "/tmp", noRisk, nil, 0, false, true, LarkDownloadOpts{})
			if !v.Unknown {
				t.Fatalf("ClassifyLarkAt(%s) must fail closed (v.Unknown=true), got %+v", tc.name, v)
			}
		})
	}
}

func TestSelfContainedCodePreservesReadOnlyInterpreterPrograms(t *testing.T) {
	gates := []proto.CommandGate{{Command: "ol", Script: "example/scripts/ol.sh", Title: "Example"}}
	readRisk := func(cmd []string) string {
		if len(cmd) >= 2 && cmd[0] == "docs" && cmd[1] == "+fetch" {
			return "read"
		}
		return ""
	}

	allowed := []struct {
		name  string
		words []string
	}{
		// Finding 1: Perl field/hash lookups and constant subscripts stay allowed.
		{name: "perl_autosplit_field_0", words: []string{"perl", "-lane", `print $F[0]`}},
		{name: "perl_autosplit_quoted_fields", words: []string{"perl", "-lane", `print "$F[0]\t$F[-1]\n"`}},
		{name: "perl_hash_bareword_lookup", words: []string{"perl", "-ne", `print $h{foo}`}},
		{name: "perl_hash_quoted_lookup", words: []string{"perl", "-ne", `print $h{"key"}`}},
		{name: "perl_hash_keyword_bareword_key", words: []string{"perl", "-ne", `print $h{system}`}},
		{name: "perl_arrow_hashref_lookup", words: []string{"perl", "-ne", `print $row->{name}`}},
		{name: "perl_arrow_arrayref_lookup", words: []string{"perl", "-ne", `print $row->[0]`}},
		{name: "perl_nested_hash_lookup", words: []string{"perl", "-ne", `print $h{a}{eval}`}},
		{name: "perl_quoted_hash_lookup", words: []string{"perl", "-ne", `print "$h{foo}\n"`}},
		{name: "perl_capture_before_literal_bracket", words: []string{"perl", "-pe", `s/(foo)/$1[ok]/`}},
		{name: "perl_literal_arrow_bracket_in_string", words: []string{"perl", "-ne", `print "a->[b]\n"`}},
		{name: "perl_defined_or_operator", words: []string{"perl", "-ne", `print $F[0] // "none"`}},

		// Finding 2: %x hex formatting stays allowed across Python and other interpreters.
		{name: "python_hex_format_percent_x", words: []string{"python3", "-c", `print("%x" % 255)`}},
		{name: "python_hex_format_multi", words: []string{"python3", "-c", `print("%x %X" % (10, 20))`}},
		{name: "perl_printf_hex_percent_x", words: []string{"perl", "-e", `printf "%x\n", 255`}},
		{name: "ruby_printf_hex_percent_x", words: []string{"ruby", "-e", `printf("%x", 255)`}},
		{name: "lua_format_hex_percent_x", words: []string{"lua", "-e", `print(string.format("%x", 255))`}},
		{name: "php_printf_hex_percent_x", words: []string{"php", "-e", `printf("%x", 255);`}},

		// Finding 3: Keywords inside regexes, strings, symbols, and variables are data, not calls.
		{name: "perl_regex_with_system_keyword", words: []string{"perl", "-ne", `print if /system/`}},
		{name: "perl_subst_with_system_keyword", words: []string{"perl", "-pe", `s/system/user/g`}},
		{name: "perl_double_quote_system_data", words: []string{"perl", "-ne", `print "system error\n"`}},
		{name: "perl_scalar_named_system", words: []string{"perl", "-ne", `my $system = "ok"; print $system`}},
		{name: "perl_fat_comma_keyword", words: []string{"perl", "-e", `my %h = (system => 1, eval => 2); print $h{system}`}},
		{name: "perl_do_inline_block", words: []string{"perl", "-e", `do { my $x = 1; print $x }`}},
		{name: "node_string_with_vm_dot", words: []string{"node", "-e", `console.log("vm.")`}},
		{name: "node_string_with_new_worker", words: []string{"node", "-e", `console.log("new Worker")`}},
		{name: "node_string_with_builtin_name", words: []string{"node", "-e", `console.log("getBuiltinModule")`}},
		{name: "node_regex_with_vm_dot", words: []string{"node", "-e", `console.log(/vm\./.test("a"))`}},
		{name: "node_dotted_vm_property", words: []string{"node", "-e", `const cfg = { vm: { id: 1 } }; console.log(cfg.vm.id)`}},
		{name: "ruby_regex_with_system_keyword", words: []string{"ruby", "-ne", `puts $_ if /system/`}},
		{name: "ruby_string_with_kernel_name", words: []string{"ruby", "-e", `puts "Kernel Process Open3 PTY"`}},
		{name: "ruby_symbol_and_hash_key_system", words: []string{"ruby", "-e", `puts({system: 1, open: 2}[:system])`}},
		{name: "ruby_safe_interpolation", words: []string{"ruby", "-e", `x = "ok"; puts "#{x} world"`}},
		{name: "ruby_array_append_operator", words: []string{"ruby", "-e", `a = []; a << 1; puts a.join(",")`}},
		{name: "lua_string_with_os_execute", words: []string{"lua", "-e", `print("os.execute")`}},
		{name: "lua_long_string_with_load", words: []string{"lua", "-e", `print([[load "x"]])`}},
		{name: "php_string_with_include", words: []string{"php", "-e", `echo "include";`}},
	}

	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if !SelfContainedCode(tc.words) {
				t.Fatalf("SelfContainedCode(%q) = false, want true", tc.words)
			}
		})
	}

	pipelines := []struct {
		name string
		cmd  string
	}{
		{
			name: "perl_lane_field_access_pipeline",
			cmd:  `lark-cli docs +fetch --doc-id example | perl -lane 'print $F[0]'`,
		},
		{
			name: "perl_regex_system_pipeline",
			cmd:  `lark-cli docs +fetch --doc-id example | perl -ne 'print if /system/'`,
		},
		{
			name: "python_hex_format_pipeline",
			cmd:  `lark-cli docs +fetch --doc-id example | python3 -c 'print("%x" % 255)'`,
		},
		{
			name: "node_vm_string_pipeline",
			cmd:  `lark-cli docs +fetch --doc-id example | node -e 'console.log("vm.")'`,
		},
		{
			name: "ruby_regex_system_pipeline",
			cmd:  `lark-cli docs +fetch --doc-id example | ruby -ne 'puts $_ if /system/'`,
		},
	}

	for _, tc := range pipelines {
		t.Run("e2e/"+tc.name, func(t *testing.T) {
			v := ClassifyLarkAt(tc.cmd, gates, "/tmp", readRisk, nil, 0, false, true, LarkDownloadOpts{})
			if v.Unknown {
				t.Fatalf("ClassifyLarkAt(%s) unexpectedly marked Unknown=true: %+v", tc.name, v)
			}
		})
	}
}

func TestRapidPerlSubAndInterpreterGuardsFailClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sigil := rapid.SampledFrom([]string{"$", "@"}).Draw(rt, "sigil")
		name := rapid.SampledFrom([]string{"x", "arr", "main::v", "main'v", "+", "-", "!", "^H"}).Draw(rt, "name")
		openCh := rapid.SampledFrom([]string{"[", "{"}).Draw(rt, "openCh")
		closeCh := "]"
		if openCh == "{" {
			closeCh = "}"
		}
		inPattern := rapid.Bool().Draw(rt, "inPattern")
		delim := rapid.SampledFrom([]string{"/", "|", "#", "!", ",", ":", "%", "+"}).Draw(rt, "delim")
		payload := fmt.Sprintf(`%s%s%s1%s`, sigil, name, openCh, closeCh)
		var expr string
		if inPattern {
			expr = fmt.Sprintf("s%s%s%sb%s", delim, payload, delim, delim)
		} else {
			expr = fmt.Sprintf("s%sa%s%s%s", delim, delim, payload, delim)
		}
		if PerlSubstitution([]string{"-pe", expr, "file.txt"}) {
			rt.Fatalf("PerlSubstitution allowed interpolated subscript %q", expr)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		delim := rapid.SampledFrom([]string{"!", "/", "|", "<", "#", "@", "~", "^", "=", "-"}).Draw(rt, "delim")
		closeDelim := delim
		if delim == "<" {
			closeDelim = ">"
		}
		code := fmt.Sprintf("puts %%x%sid%s", delim, closeDelim)
		if SelfContainedCode([]string{"ruby", "-e", code}) {
			rt.Fatalf("SelfContainedCode allowed ruby %%x with delimiter %q: %s", delim, code)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		idx := rapid.IntRange(-100, 100).Draw(rt, "idx")
		key := rapid.SampledFrom([]string{"foo", "bar", "system", "open", "eval", "use"}).Draw(rt, "key")
		quoted := rapid.Bool().Draw(rt, "quoted")
		var code string
		if quoted {
			code = fmt.Sprintf(`print "$F[%d] $h{%s}\n"`, idx, key)
		} else {
			code = fmt.Sprintf(`print $F[%d], $h{%s}`, idx, key)
		}
		if !SelfContainedCode([]string{"perl", "-lane", code}) {
			rt.Fatalf("SelfContainedCode rejected read-only Perl constant subscript %q", code)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		kw := rapid.SampledFrom([]string{"system", "exec", "eval", "open", "use", "do", "require", "fork"}).Draw(rt, "kw")
		if !SelfContainedCode([]string{"perl", "-ne", fmt.Sprintf("print if /%s/", kw)}) {
			rt.Fatalf("SelfContainedCode rejected Perl regex matching keyword %q", kw)
		}
		if !SelfContainedCode([]string{"ruby", "-ne", fmt.Sprintf("puts $_ if /%s/", kw)}) {
			rt.Fatalf("SelfContainedCode rejected Ruby regex matching keyword %q", kw)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		val := rapid.IntRange(0, 65535).Draw(rt, "val")
		spec := rapid.SampledFrom([]string{"%x", "%X", "%02x", "%#x"}).Draw(rt, "spec")
		code := fmt.Sprintf(`print("%s" %% %d)`, spec, val)
		if !SelfContainedCode([]string{"python3", "-c", code}) {
			rt.Fatalf("SelfContainedCode rejected Python hex format %q", code)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		lit := rapid.SampledFrom([]string{"vm.", "new Worker", "getBuiltinModule", "createRequire", "spawn_sync", "Function()"}).Draw(rt, "lit")
		quote := rapid.SampledFrom([]string{`"`, `'`}).Draw(rt, "quote")
		code := fmt.Sprintf(`console.log(%s%s%s)`, quote, lit, quote)
		if !SelfContainedCode([]string{"node", "-e", code}) {
			rt.Fatalf("SelfContainedCode rejected Node string literal %q", code)
		}
	})
}
