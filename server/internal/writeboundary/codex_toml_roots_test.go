package writeboundary

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func parseTOMLStringScalarForTest(raw string) (any, bool) {
	if len(raw) < 2 {
		return nil, false
	}
	if raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		if strings.ContainsRune(raw[1:len(raw)-1], '\'') {
			return nil, false
		}
		return raw[1 : len(raw)-1], true
	}
	if raw[0] == '"' && raw[len(raw)-1] == '"' {
		s, err := strconv.Unquote(raw)
		if err != nil {
			return nil, false
		}
		return s, true
	}
	return nil, false
}

func TestCodexConfigWritableRootsTOMLForms(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "section_with_inline_comment",
			body: "[sandbox_workspace_write] # extra writable dirs\nwritable_roots = [\"/extra/a\", '/extra/b']\n",
			want: []string{"/extra/a", "/extra/b"},
		},
		{
			name: "section_with_spaces",
			body: "[ sandbox_workspace_write ]\nwritable_roots = [\"/extra/spaced\"]\n",
			want: []string{"/extra/spaced"},
		},
		{
			name: "quoted_section_and_key",
			body: "[\"sandbox_workspace_write\"] # quoted\n\"writable_roots\" = [\"/extra/quoted\"]\n",
			want: []string{"/extra/quoted"},
		},
		{
			name: "literal_quoted_section_and_key",
			body: "['sandbox_workspace_write']\n'writable_roots' = ['/extra/lit']\n",
			want: []string{"/extra/lit"},
		},
		{
			name: "root_dotted_key",
			body: "model = \"gpt-5\"\nsandbox_workspace_write.writable_roots = [\"/extra/dotted\", '/extra/two']\n[other]\nx = 1\n",
			want: []string{"/extra/dotted", "/extra/two"},
		},
		{
			name: "root_dotted_key_multiline_and_quoted",
			body: "\"sandbox_workspace_write\" . 'writable_roots' = [\n  \"/extra/m1\",\n  '/extra/m2',\n]\n",
			want: []string{"/extra/m1", "/extra/m2"},
		},
		{
			name: "root_inline_table",
			body: "sandbox_workspace_write = { network_access = true, writable_roots = [\"/extra/inline\", '/extra/t2'] }\n",
			want: []string{"/extra/inline", "/extra/t2"},
		},
		{
			name: "root_inline_table_with_nested_strings_and_commas",
			body: "sandbox_workspace_write = { label = \"a, b = [1]\", nested = { k = \"v\" }, \"writable_roots\" = [\"/extra/after-comma\"] }\n",
			want: []string{"/extra/after-comma"},
		},
		{
			name: "dotted_key_inside_other_section_ignored",
			body: "[other]\nsandbox_workspace_write.writable_roots = [\"/wrong/section\"]\n",
			want: nil,
		},
		{
			name: "inline_table_inside_other_section_ignored",
			body: "[other]\nsandbox_workspace_write = { writable_roots = [\"/wrong/inline\"] }\n",
			want: nil,
		},
		{
			name: "array_of_tables_ignored",
			body: "[[sandbox_workspace_write]]\nwritable_roots = [\"/wrong/aot\"]\n",
			want: nil,
		},
		{
			name: "subtable_ignored",
			body: "[sandbox_workspace_write.nested]\nwritable_roots = [\"/wrong/sub\"]\n",
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CodexConfigWritableRoots(tc.body, parseTOMLStringScalarForTest)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("CodexConfigWritableRoots = %v, want nil", got)
				}
				return
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("CodexConfigWritableRoots = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexConfigWritableRootsTOMLProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 3).Draw(rt, "n")
		want := make([]string, n)
		encoded := make([]string, n)
		for i := range n {
			seg := rapid.StringMatching(`[a-z0-9_-]{1,8}`).Draw(rt, "seg")
			p := "/opt/" + seg
			want[i] = p
			if rapid.Bool().Draw(rt, "singleQuote") {
				encoded[i] = "'" + p + "'"
			} else {
				encoded[i] = strconv.Quote(p)
			}
		}
		arr := "[" + strings.Join(encoded, ", ") + "]"
		form := rapid.IntRange(0, 4).Draw(rt, "form")
		var body string
		switch form {
		case 0:
			ws := rapid.SampledFrom([]string{"", " ", "  "}).Draw(rt, "ws")
			comment := rapid.SampledFrom([]string{"", " # comment", " # [other]"}).Draw(rt, "comment")
			body = "[" + ws + "sandbox_workspace_write" + ws + "]" + comment + "\nwritable_roots = " + arr + "\n"
		case 1:
			sec := rapid.SampledFrom([]string{`"sandbox_workspace_write"`, `'sandbox_workspace_write'`, `sandbox_workspace_write`}).Draw(rt, "sec")
			key := rapid.SampledFrom([]string{`"writable_roots"`, `'writable_roots'`, `writable_roots`}).Draw(rt, "key")
			body = "[" + sec + "]\n" + key + " = " + arr + "\n"
		case 2:
			k1 := rapid.SampledFrom([]string{`sandbox_workspace_write`, `"sandbox_workspace_write"`, `'sandbox_workspace_write'`}).Draw(rt, "k1")
			k2 := rapid.SampledFrom([]string{`writable_roots`, `"writable_roots"`, `'writable_roots'`}).Draw(rt, "k2")
			body = k1 + "." + k2 + " = " + arr + "\n"
		case 3:
			k := rapid.SampledFrom([]string{`writable_roots`, `"writable_roots"`, `'writable_roots'`}).Draw(rt, "k")
			body = "sandbox_workspace_write = { network_access = true, " + k + " = " + arr + " }\n"
		case 4:
			// Inside another section, neither dotted key nor inline table defines top-level sandbox_workspace_write.
			other := rapid.SampledFrom([]string{"other", "profiles.dev", "sandbox_workspace_write.sub"}).Draw(rt, "other")
			body = "[" + other + "]\nsandbox_workspace_write.writable_roots = " + arr + "\nsandbox_workspace_write = { writable_roots = " + arr + " }\n"
			if got := CodexConfigWritableRoots(body, parseTOMLStringScalarForTest); got != nil {
				rt.Fatalf("CodexConfigWritableRoots under [%s] = %v, want nil", other, got)
			}
			return
		}
		got := CodexConfigWritableRoots(body, parseTOMLStringScalarForTest)
		if !slices.Equal(got, want) {
			rt.Fatalf("form=%d body=%q: got %v, want %v", form, body, got, want)
		}
	})
}
