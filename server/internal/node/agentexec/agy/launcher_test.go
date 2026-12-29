package agy

import "testing"

func TestParseAgyProxyShellOverride(t *testing.T) {
	t.Run("positive_functions", func(t *testing.T) {
		cases := []struct {
			name      string
			def       string
			wantHTTPS string
			wantAll   string
			wantNoPxy string
		}{
			{
				name: "bash_multiline_proxy_wrapper",
				def: `agy ()
{
    HTTPS_PROXY=http://127.0.0.1:7890 HTTP_PROXY=http://127.0.0.1:7890 ALL_PROXY=socks5://127.0.0.1:7890 NO_PROXY=localhost,127.0.0.1 command agy "$@"
}`,
				wantHTTPS: "http://127.0.0.1:7890",
				wantAll:   "socks5://127.0.0.1:7890",
				wantNoPxy: "localhost,127.0.0.1,::1",
			},
			{
				name: "zsh_export_then_exec_abs_path",
				def: `agy () {
	export HTTPS_PROXY="http://127.0.0.1:7890"
	export NO_PROXY="example.internal,localhost"
	exec /Users/me/.local/bin/agy "$@"
}`,
				wantHTTPS: "http://127.0.0.1:7890",
				wantNoPxy: "localhost,127.0.0.1,::1,example.internal",
			},
			{
				name: "env_prefix_form",
				def: `agy() {
  env HTTPS_PROXY=http://127.0.0.1:8080 agy "$@"
}`,
				wantHTTPS: "http://127.0.0.1:8080",
				wantNoPxy: "localhost,127.0.0.1,::1",
			},
			{
				name: "command_double_dash",
				def: `agy() {
  https_proxy=http://127.0.0.1:7890 command -- agy "$@"
}`,
				wantNoPxy: "localhost,127.0.0.1,::1",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := ParseProxyOverride("", tc.def)
				if !ok {
					t.Fatalf("ParseProxyOverride(%s) = false, want true", tc.name)
				}
				if tc.wantHTTPS != "" && got["HTTPS_PROXY"] != tc.wantHTTPS {
					t.Errorf("HTTPS_PROXY = %q, want %q", got["HTTPS_PROXY"], tc.wantHTTPS)
				}
				if tc.wantAll != "" && got["ALL_PROXY"] != tc.wantAll {
					t.Errorf("ALL_PROXY = %q, want %q", got["ALL_PROXY"], tc.wantAll)
				}
				if got["NO_PROXY"] != tc.wantNoPxy || got["no_proxy"] != tc.wantNoPxy {
					t.Errorf("NO_PROXY/no_proxy = (%q, %q), want %q", got["NO_PROXY"], got["no_proxy"], tc.wantNoPxy)
				}
			})
		}
	})

	t.Run("positive_alias", func(t *testing.T) {
		aliases := "agy\x1fHTTPS_PROXY=http://127.0.0.1:7890\x1fNO_PROXY=corp.local\x1fagy\x1f\x1e"
		got, ok := ParseProxyOverride(aliases, "")
		if !ok {
			t.Fatal("expected proxy-only agy alias to be accepted")
		}
		if got["HTTPS_PROXY"] != "http://127.0.0.1:7890" {
			t.Fatalf("HTTPS_PROXY = %q", got["HTTPS_PROXY"])
		}
		if got["NO_PROXY"] != "localhost,127.0.0.1,::1,corp.local" {
			t.Fatalf("NO_PROXY = %q", got["NO_PROXY"])
		}
	})

	t.Run("fail_closed_cases", func(t *testing.T) {
		proxyFunc := `agy() { HTTPS_PROXY=http://127.0.0.1:7890 command agy "$@"; }`
		cases := []struct {
			name    string
			aliases string
			def     string
		}{
			{"empty", "", ""},
			{"non_proxy_env_account", "", `agy() { HTTPS_PROXY=http://127.0.0.1:7890 AGY_ACCOUNT=work command agy "$@"; }`},
			{"non_proxy_env_home", "", `agy() { HOME=/tmp/other HTTPS_PROXY=http://127.0.0.1:7890 command agy "$@"; }`},
			{"non_proxy_env_gemini_key", "", `agy() { GEMINI_API_KEY=secret HTTPS_PROXY=http://127.0.0.1:7890 command agy "$@"; }`},
			{"extra_model_flag", "", `agy() { HTTPS_PROXY=http://127.0.0.1:7890 command agy --model custom "$@"; }`},
			{"extra_remote_flag", "", `agy() { HTTPS_PROXY=http://127.0.0.1:7890 command agy --remote-agent "$@"; }`},
			{"missing_arg_forward", "", `agy() { HTTPS_PROXY=http://127.0.0.1:7890 command agy; }`},
			{"dynamic_proxy_var", "", `agy() { HTTPS_PROXY="$MY_PROXY" command agy "$@"; }`},
			{"command_substitution", "", `agy() { HTTPS_PROXY="$(get_proxy)" command agy "$@"; }`},
			{"branch_inside_function", "", `agy() { if true; then HTTPS_PROXY=http://127.0.0.1:7890 command agy "$@"; fi; }`},
			{"extra_statement", "", `agy() { echo hi; HTTPS_PROXY=http://127.0.0.1:7890 command agy "$@"; }`},
			{"pipeline", "", `agy() { HTTPS_PROXY=http://127.0.0.1:7890 command agy "$@" | cat; }`},
			{"env_reset_flag", "", `agy() { env -i HTTPS_PROXY=http://127.0.0.1:7890 agy "$@"; }`},
			{"different_binary", "", `agy() { HTTPS_PROXY=http://127.0.0.1:7890 command claude "$@"; }`},
			{"invalid_proxy_url", "", `agy() { HTTPS_PROXY=not-a-valid-url command agy "$@"; }`},
			{"only_no_proxy", "", `agy() { NO_PROXY=localhost command agy "$@"; }`},
			{"alias_with_flag_overrides_proxy_func", "agy\x1fagy\x1f--model\x1flocal-override\x1f\x1e", proxyFunc},
			{"alias_with_non_proxy_env", "agy\x1fAGY_ACCOUNT=a\x1fHTTPS_PROXY=http://127.0.0.1:7890\x1fagy\x1f\x1e", ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got, ok := ParseProxyOverride(tc.aliases, tc.def); ok {
					t.Fatalf("case %s accepted unexpectedly: %+v", tc.name, got)
				}
			})
		}
	})
}
