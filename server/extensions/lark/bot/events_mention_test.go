package bot

import (
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestResolvePlaceholdersPrefixCollisionAndNoCascade(t *testing.T) {
	t.Run("longer_keys_never_corrupted_by_shorter_prefix", func(t *testing.T) {
		mentions := []mention{
			{Key: "@_user_1", Name: "Alice"},
			{Key: "@_user_10", Name: "Bob"},
			{Key: "@_user_11", Name: "Carol"},
		}
		got := resolvePlaceholders("@_user_10 and @_user_11 and @_user_1", mentions)
		want := "@Bob and @Carol and @Alice"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("unlisted_longer_key_not_partially_corrupted", func(t *testing.T) {
		mentions := []mention{
			{Key: "@_user_1", Name: "Alice"},
		}
		got := resolvePlaceholders("ping @_user_10 then @_user_1", mentions)
		want := "ping @_user_10 then @Alice"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("display_name_containing_another_key_never_cascades", func(t *testing.T) {
		mentions := []mention{
			{Key: "@_user_1", Name: "Alice @_user_2"},
			{Key: "@_user_2", Name: "Bob"},
		}
		got := resolvePlaceholders("@_user_1 asked @_user_2", mentions)
		want := "@Alice @_user_2 asked @Bob"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("empty_name_strips_placeholder_without_bare_at", func(t *testing.T) {
		mentions := []mention{
			{Key: "@_user_1", Name: ""},
			{Key: "@_user_2", Name: "   "},
		}
		got := resolvePlaceholders("@_user_1 @_user_2 hello @_user_10", mentions)
		want := "hello @_user_10"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("adjacent_mentions_and_punctuation", func(t *testing.T) {
		mentions := []mention{
			{Key: "@_user_1", Name: "Alice"},
			{Key: "@_user_2", Name: "Bob"},
		}
		got := resolvePlaceholders("(@_user_1,@_user_2) @_user_1@_user_2!", mentions)
		want := "(@Alice,@Bob) @Alice@Bob!"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestExtractPostTextHardening(t *testing.T) {
	mentions := []mention{
		{Key: "@_user_1", Name: "Alice", ID: struct {
			OpenID  string `json:"open_id"`
			UserID  string `json:"user_id"`
			UnionID string `json:"union_id"`
		}{OpenID: "ou_alice", UserID: "u_alice", UnionID: "on_alice"}},
		{Key: "@_user_2", Name: "Bob @_user_1", ID: struct {
			OpenID  string `json:"open_id"`
			UserID  string `json:"user_id"`
			UnionID string `json:"union_id"`
		}{OpenID: "ou_bob"}},
	}

	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "at_fallback_by_open_id_and_spacing",
			content: `{"en_us":{"title":"Review","content":[[{"tag":"at","user_id":"ou_alice","user_name":""},{"tag":"text","text":"please check"}]]}}`,
			want:    "Review\n@Alice please check",
		},
		{
			name:    "at_fallback_by_user_id_union_id_and_key",
			content: `{"en_us":{"content":[[{"tag":"at","user_id":"u_alice"},{"tag":"at","user_id":"on_alice"},{"tag":"at","user_id":"@_user_1"}]]}}`,
			want:    "@Alice @Alice @Alice",
		},
		{
			name:    "at_all_and_empty_at_never_emit_bare_at",
			content: `{"en_us":{"content":[[{"tag":"at","user_id":"all","user_name":""},{"tag":"at","user_id":"","user_name":""},{"tag":"at","user_id":"","user_name":"@"},{"tag":"text","text":"standup now"}]]}}`,
			want:    "@all standup now",
		},
		{
			name:    "at_display_name_not_rescanned_for_placeholders",
			content: `{"en_us":{"content":[[{"tag":"at","user_id":"ou_bob","user_name":""},{"tag":"text","text":"and @_user_1"}]]}}`,
			want:    "@Bob @_user_1 and @Alice",
		},
		{
			name:    "spacing_preserves_punctuation_and_styled_text_runs",
			content: `{"en_us":{"content":[[{"tag":"text","text":"("},{"tag":"at","user_id":"ou_alice"},{"tag":"text","text":")"},{"tag":"text","text":", "},{"tag":"text","text":"hel"},{"tag":"text","text":"lo"}]]}}`,
			want:    "(@Alice), hello",
		},
		{
			name:    "links_markdown_and_code_block",
			content: `{"en_us":{"title":"Notes","content":[[{"tag":"text","text":"See"},{"tag":"a","text":"Docs","href":"https://example.com/docs"},{"tag":"text","text":"and"},{"tag":"a","text":"https://example.com/raw","href":"https://example.com/raw"}],[{"tag":"md","text":"**bold** @_user_1"}],[{"tag":"text","text":"Snippet:"},{"tag":"code_block","language":"GO","text":"fmt.Println(\"` + "```" + `\")\n"}]]}}`,
			want:    "Notes\nSee [Docs](https://example.com/docs) and https://example.com/raw\n**bold** @Alice\nSnippet:\n````go\nfmt.Println(\"```\")\n````",
		},
		{
			name:    "flat_unwrapped_post_body",
			content: `{"title":"Flat","content":[[{"tag":"at","user_id":"ou_alice"},{"tag":"text","text":"check"},{"tag":"a","text":"","href":"https://example.com/link"}]]}`,
			want:    "Flat\n@Alice check https://example.com/link",
		},
		{
			name:    "unknown_locale_key_decoded_as_post_body",
			content: `{"ko_kr":{"title":"Sync","content":[[{"tag":"at","user_id":"ou_alice"},{"tag":"text","text":"ready"}]]}}`,
			want:    "Sync\n@Alice ready",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := extractPostText(tc.content, mentions)
			if err != nil {
				t.Fatalf("extractPostText error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("extractPostText =\n%q\nwant:\n%q", got, tc.want)
			}
			for _, tok := range strings.Fields(got) {
				if tok == "@" {
					t.Fatalf("extractPostText emitted bare '@' in %q", got)
				}
			}
		})
	}
}

func TestRapidResolvePlaceholdersSinglePass(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Draw a subset of overlapping numeric mention IDs (1..25) to stress prefix collisions
		// such as @_user_1 vs @_user_10..@_user_19 and @_user_2 vs @_user_20..@_user_25.
		keyIDs := rapid.SliceOfNDistinct(rapid.IntRange(1, 25), 1, 12, func(v int) int { return v }).Draw(rt, "keyIDs")
		allKeys := make([]string, len(keyIDs))
		for i, id := range keyIDs {
			allKeys[i] = fmt.Sprintf("@_user_%d", id)
		}

		mentions := make([]mention, len(allKeys))
		wantByKey := make(map[string]string, len(allKeys))
		for i, key := range allKeys {
			var name string
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("nameKind_%d", i)) {
			case 0:
				// Adversarial display name containing another mention key.
				other := rapid.SampledFrom(allKeys).Draw(rt, fmt.Sprintf("refKey_%d", i))
				name = fmt.Sprintf("User%d %s", i, other)
			case 1:
				// Display name literally equal to another mention key.
				name = rapid.SampledFrom(allKeys).Draw(rt, fmt.Sprintf("exactKey_%d", i))
			case 2:
				// Empty display name strips the placeholder.
				name = ""
			default:
				name = "Name_" + rapid.StringMatching(`[a-zA-Z0-9]{1,8}`).Draw(rt, fmt.Sprintf("plainName_%d", i))
			}
			mentions[i] = mention{Key: key, Name: name}
			if strings.TrimSpace(name) != "" {
				wantByKey[key] = "@" + strings.TrimSpace(name)
			} else {
				wantByKey[key] = ""
			}
		}

		// Build a sequence of well-separated tokens: mapped keys, unmapped longer-prefix keys,
		// and plain words. Compute the exact single-pass expectation directly from the token list.
		tokenCount := rapid.IntRange(1, 16).Draw(rt, "tokenCount")
		inTokens := make([]string, 0, tokenCount)
		wantTokens := make([]string, 0, tokenCount)
		for i := range tokenCount {
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("tokKind_%d", i)) {
			case 0:
				k := rapid.SampledFrom(allKeys).Draw(rt, fmt.Sprintf("mappedTok_%d", i))
				inTokens = append(inTokens, k)
				wantTokens = append(wantTokens, wantByKey[k])
			case 1:
				// Construct an unmapped key that shares a prefix with a mapped key (e.g. @_user_1 -> @_user_199).
				base := rapid.SampledFrom(allKeys).Draw(rt, fmt.Sprintf("prefixBase_%d", i))
				unmapped := base + "99"
				inTokens = append(inTokens, unmapped)
				wantTokens = append(wantTokens, unmapped)
			case 2:
				// Mapped key followed directly by punctuation.
				k := rapid.SampledFrom(allKeys).Draw(rt, fmt.Sprintf("punctKey_%d", i))
				p := rapid.SampledFrom([]string{",", ".", "!", ":", ")"}).Draw(rt, fmt.Sprintf("punct_%d", i))
				inTokens = append(inTokens, k+p)
				wantTokens = append(wantTokens, wantByKey[k]+p)
			default:
				word := rapid.StringMatching(`[a-z]{1,8}`).Draw(rt, fmt.Sprintf("word_%d", i))
				inTokens = append(inTokens, word)
				wantTokens = append(wantTokens, word)
			}
		}

		input := strings.Join(inTokens, " ")
		want := strings.TrimSpace(strings.Join(wantTokens, " "))
		got := resolvePlaceholders(input, mentions)
		if got != want {
			rt.Fatalf("resolvePlaceholders(%q) =\n%q\nwant:\n%q\nmentions=%+v", input, got, want, mentions)
		}
	})
}
