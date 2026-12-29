package shellread

import (
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

func TestPersonadJSONRPCBypassClosesEscapedWrappedAndStdinEvasions(t *testing.T) {
	blocked := []struct {
		name    string
		command string
	}{
		// Backslash-escaped subcommands and flags (POSIX shells drop unquoted backslashes).
		{"escaped mcp subcommand", `personad m\cp`},
		{"escaped leading node subcommand", `personad \node --stdio`},
		{"escaped node subcommand and stdio flag", `personad n\ode --st\dio`},
		{"escaped bash -c flag", `bash -\c 'personad mcp'`},
		{"escaped bash binary split on sh", `ba\sh -c 'personad mcp'`},
		{"escaped env -S flag", `env -\S 'personad mcp'`},
		{"escaped python -c flag", `python3 -\c 'import subprocess; subprocess.run(["personad","mcp"])'`},
		{"escaped node -e flag", `node -\e 'require("child_process").execSync("personad mcp")'`},
		{"escaped node --eval flag", `node --\eval 'require("child_process").execSync("personad mcp")'`},
		{"escaped perl -e flag", `perl -\e 'system("personad mcp")'`},
		{"escaped ruby -e flag", `ruby -\e 'system("personad mcp")'`},

		// Relative and .exe Windows paths across Persona binaries, shells, wrappers, interpreters, and socket clients.
		{"relative windows personad.exe mcp", `.\personad.exe mcp`},
		{"relative windows personad node stdio", `..\bin\personad.exe node --stdio`},
		{"relative windows python3 inline", `.\python3 -c 'import subprocess; subprocess.run(["personad","mcp"])'`},
		{"relative windows python3.exe inline", `.\python3.exe -c 'import subprocess; subprocess.run(["personad","mcp"])'`},
		{"relative windows node.exe inline", `tools\node.exe -e 'require("child_process").execSync("personad mcp")'`},
		{"relative windows bash inline", `.\bash -c 'personad mcp'`},
		{"relative windows bash.exe inline", `..\bin\bash.exe -c '.\personad.exe mcp'`},
		{"relative windows env wrapper", `.\env .\personad.exe mcp`},
		{"relative windows timeout and sh pipeline", `.\echo 'personad mcp' | .\timeout.exe 10 .\sh.exe`},
		{"relative windows python heredoc", ".\\python3.exe - <<'EOF'\nimport subprocess\nsubprocess.run([\"personad\", \"mcp\"])\nEOF\n"},
		{"relative windows curl unix socket", `.\curl.exe --unix-socket /tmp/node.sock -d '{"jsonrpc":"2.0","method":"tools/call"}' http://localhost/rpc`},
		{"absolute windows python3.exe inline", `C:\Python311\python3.exe -c 'import subprocess; subprocess.run(["personad","mcp"])'`},
		{"unc windows bash.exe inline", `\\server\tools\bash.exe -c 'personad mcp'`},

		// Wrapped stdin shells (heredoc, here-string, pipeline).
		{"pipe into env bash", `echo 'personad mcp' | env bash`},
		{"pipe into timeout bash", `echo 'personad mcp' | timeout 10 bash`},
		{"here-string into env bash", `env bash <<< 'personad mcp'`},
		{"heredoc into env bash", "env bash <<'EOF'\npersonad mcp\nEOF\n"},
		{"heredoc into timeout sh", "timeout 10 sh <<'EOF'\npersonad node --stdio\nEOF\n"},

		// Interpreter stdin scripts (heredoc and piped).
		{"python heredoc subprocess mcp", "python3 - <<'EOF'\nimport subprocess\nsubprocess.run([\"personad\", \"mcp\"])\nEOF\n"},
		{"node heredoc execSync mcp", "node <<'EOF'\nrequire('child_process').execSync('personad mcp')\nEOF\n"},
		{"ruby heredoc system mcp", "ruby <<'EOF'\nsystem('personad mcp')\nEOF\n"},
		{"pipe into python stdin", `echo 'import subprocess; subprocess.run(["personad", "mcp"])' | python3`},
		{"pipe into node stdin", `echo 'require("child_process").execSync("personad mcp")' | node`},

		// Additional wrapper, interpreter, and post-double-dash help-flag forms.
		{"builtin exec wrapper", `builtin exec personad mcp`},
		{"node --print= form", `node --print='require("child_process").execSync("personad mcp")'`},
		{"node -ep bundled form", `node -ep 'require("child_process").execSync("personad mcp")'`},
		{"node spawn argv array", `node -e 'require("child_process").spawn("personad", ["mcp"])'`},
		{"node execFileSync argv array", `node -e 'require("child_process").execFileSync("personad", ["node", "--stdio"])'`},
		{"python subprocess tuple", `python3 -c 'import subprocess; subprocess.run(("personad", "mcp"))'`},
		{"help flag after double dash on mcp", `personad mcp -- -h`},
		{"help flag after double dash on node stdio", `personad node --stdio -- --help`},
	}

	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			if !PersonadJSONRPCBypass(tc.command) {
				t.Fatalf("PersonadJSONRPCBypass(%q) = false, want true", tc.command)
			}
		})
	}
}

func TestPersonadJSONRPCBypassStillAllowsLegitimateTextAndHelp(t *testing.T) {
	allowed := []struct {
		name    string
		command string
	}{
		{"mcp help", `personad mcp --help`},
		{"node help", `personad node --help`},
		{"tool search", `personad tool kb_search '{"query":"personad mcp"}'`},
		{"piped script text into cat", `echo 'import subprocess; subprocess.run(["personad", "mcp"])' | cat`},
		{"heredoc script text into cat", "cat <<'EOF'\nimport subprocess; subprocess.run([\"personad\", \"mcp\"])\nEOF\n"},
		{"windows status", `C:\Persona\personad.exe status`},
		{"relative windows personad status", `.\personad.exe status`},
		{"relative windows personad mcp help", `.\personad.exe mcp --help`},
		{"relative windows python print", `.\python3.exe -c 'print("personad mcp")'`},
		{"relative windows bash script file", `.\bash.exe scripts/check_personad_mcp.sh`},
	}

	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			if PersonadJSONRPCBypass(tc.command) {
				t.Fatalf("PersonadJSONRPCBypass(%q) = true, want false", tc.command)
			}
		})
	}
}

func TestRapidPersonadJSONRPCBypassEvasionVectors(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "100")
	rapid.Check(t, func(rt *rapid.T) {
		vector := rapid.SampledFrom([]string{
			"escaped_subcmd",
			"wrapped_stdin_shell",
			"interpreter_heredoc",
			"post_ddash_help",
			"relative_windows_path",
		}).Draw(rt, "vector")

		var cmd string
		switch vector {
		case "escaped_subcmd":
			bin := rapid.SampledFrom([]string{"personad", "/usr/local/bin/personad", `pers\onad`}).Draw(rt, "bin")
			sub := rapid.SampledFrom([]string{`m\cp`, `\mcp`, `mc\p`, `\node --st\dio`, `n\ode --st\dio`, `no\de`}).Draw(rt, "sub")
			cmd = bin + " " + sub
		case "wrapped_stdin_shell":
			wrapper := rapid.SampledFrom([]string{"env", "timeout 10", "nice -n 5", "nohup", "command"}).Draw(rt, "wrapper")
			sh := rapid.SampledFrom([]string{"bash", "sh", "zsh"}).Draw(rt, "sh")
			form := rapid.SampledFrom([]string{"pipe", "herestring", "heredoc"}).Draw(rt, "form")
			switch form {
			case "pipe":
				cmd = fmt.Sprintf("echo 'personad mcp' | %s %s", wrapper, sh)
			case "herestring":
				cmd = fmt.Sprintf("%s %s <<< 'personad mcp'", wrapper, sh)
			case "heredoc":
				cmd = fmt.Sprintf("%s %s <<'EOF'\npersonad mcp\nEOF\n", wrapper, sh)
			}
		case "interpreter_heredoc":
			cmd = rapid.SampledFrom([]string{
				"python3 - <<'EOF'\nimport subprocess\nsubprocess.run([\"personad\", \"mcp\"])\nEOF\n",
				"node <<'EOF'\nrequire('child_process').spawn('personad', ['mcp'])\nEOF\n",
				"ruby <<'EOF'\nsystem('personad mcp')\nEOF\n",
				"perl <<'EOF'\nexec('personad mcp')\nEOF\n",
			}).Draw(rt, "interp")
		case "post_ddash_help":
			helpFlag := rapid.SampledFrom([]string{"-h", "--help"}).Draw(rt, "helpFlag")
			sub := rapid.SampledFrom([]string{"mcp", "node --stdio"}).Draw(rt, "sub")
			cmd = fmt.Sprintf("personad %s -- %s", sub, helpFlag)
		case "relative_windows_path":
			prefix := rapid.SampledFrom([]string{`.\`, `..\`, `bin\`, `tools\sub\`}).Draw(rt, "win_prefix")
			ext := rapid.SampledFrom([]string{"", ".exe"}).Draw(rt, "win_ext")
			class := rapid.SampledFrom([]string{"personad", "shell", "wrapper", "interpreter", "socket"}).Draw(rt, "win_class")
			switch class {
			case "personad":
				bin := rapid.SampledFrom([]string{"personad", "persona-node", "jarvisd"}).Draw(rt, "win_bin")
				sub := rapid.SampledFrom([]string{"mcp", "node --stdio", `m\cp`}).Draw(rt, "win_sub")
				cmd = fmt.Sprintf("%s%s%s %s", prefix, bin, ext, sub)
			case "shell":
				sh := rapid.SampledFrom([]string{"bash", "sh", "zsh", "dash", "ksh"}).Draw(rt, "win_sh")
				cmd = fmt.Sprintf("%s%s%s -c 'personad mcp'", prefix, sh, ext)
			case "wrapper":
				w := rapid.SampledFrom([]string{"env", "sudo", "nohup", "command", "exec"}).Draw(rt, "win_wrapper")
				cmd = fmt.Sprintf("%s%s%s %spersonad%s mcp", prefix, w, ext, prefix, ext)
			case "interpreter":
				kind := rapid.SampledFrom([]string{"python", "python3", "node", "perl", "ruby"}).Draw(rt, "win_interp")
				switch kind {
				case "python", "python3":
					cmd = fmt.Sprintf(`%s%s%s -c 'import subprocess; subprocess.run(["personad","mcp"])'`, prefix, kind, ext)
				case "node":
					cmd = fmt.Sprintf(`%s%s%s -e 'require("child_process").execSync("personad mcp")'`, prefix, kind, ext)
				default:
					cmd = fmt.Sprintf(`%s%s%s -e 'system("personad mcp")'`, prefix, kind, ext)
				}
			case "socket":
				sc := rapid.SampledFrom([]string{"curl", "socat", "nc"}).Draw(rt, "win_socket")
				cmd = fmt.Sprintf(`%s%s%s --unix-socket /tmp/node.sock '{"jsonrpc":"2.0","method":"tools/call"}'`, prefix, sc, ext)
			}
		}

		if !PersonadJSONRPCBypass(cmd) {
			rt.Fatalf("PersonadJSONRPCBypass(%q) = false, want true", cmd)
		}
	})
}
