package sharedelegation_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"pgregory.net/rapid"
)

func TestWithoutSecretEnvStripsCaseFoldedAndDuplicateKeys(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "uppercase_key",
			raw:  `{"prompt":"run build","SECRET_ENV":{"API_KEY":"op://vault/item/field"}}`,
		},
		{
			name: "mixed_case_key",
			raw:  `{"prompt":"run build","Secret_Env":{"API_KEY":"op://vault/item/field"}}`,
		},
		{
			name: "unicode_escaped_key",
			raw:  `{"prompt":"run build","s\u0065cret_env":{"API_KEY":"op://vault/item/field"}}`,
		},
		{
			name: "duplicate_lowercase_and_uppercase",
			raw:  `{"prompt":"run build","secret_env":null,"SECRET_ENV":{"API_KEY":"op://vault/item/field"}}`,
		},
		{
			name: "duplicate_exact_keys",
			raw:  `{"prompt":"run build","secret_env":{"A":"op://vault/a/1"},"secret_env":{"B":"op://vault/b/2"}}`,
		},
		{
			name: "malformed_json_containing_secret_env",
			raw:  `{"prompt":"run build","SECRET_ENV":{"API_KEY":"op://vault/item/field"}`,
		},
		{
			name: "trailing_tokens_containing_secret_env",
			raw:  `{"prompt":"run build"}{"SECRET_ENV":{"API_KEY":"op://vault/item/field"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sharedelegation.WithoutSecretEnv(json.RawMessage(tc.raw))
			s := string(got)
			if strings.Contains(strings.ToLower(s), "secret_env") || strings.Contains(s, "op://") || strings.Contains(s, "API_KEY") {
				t.Fatalf("WithoutSecretEnv leaked secret_env: %s", s)
			}
			var decoded map[string]any
			if err := json.Unmarshal(got, &decoded); err != nil {
				t.Fatalf("WithoutSecretEnv returned invalid JSON %q: %v", s, err)
			}
			if !strings.HasPrefix(tc.name, "malformed") && !strings.HasPrefix(tc.name, "trailing") {
				if decoded["prompt"] != "run build" {
					t.Fatalf("prompt lost after stripping secret_env: %s", s)
				}
			}
		})
	}
}

func TestCheckSecretEnvArgRejectsDuplicateAndCaseFoldedConflicts(t *testing.T) {
	bad := []struct {
		name string
		raw  string
	}{
		{
			name: "duplicate_exact_invalid_then_null",
			raw:  `{"prompt":"x","secret_env":"not-an-object","secret_env":null}`,
		},
		{
			name: "duplicate_case_variant_invalid_then_exact_null",
			raw:  `{"prompt":"x","SECRET_ENV":"not-an-object","secret_env":null}`,
		},
		{
			name: "duplicate_case_variant_objects",
			raw:  `{"prompt":"x","secret_env":{"A":"op://v/i/a"},"SECRET_ENV":{"B":"op://v/i/b"}}`,
		},
		{
			name: "uppercase_non_string_value",
			raw:  `{"prompt":"x","SECRET_ENV":{"A":123}}`,
		},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if err := sharedelegation.CheckSecretEnvArg(json.RawMessage(tc.raw)); err == nil {
				t.Fatalf("CheckSecretEnvArg(%s) = nil, want error", tc.raw)
			}
		})
	}

	good := []struct {
		name string
		raw  string
	}{
		{name: "no_secret_env", raw: `{"prompt":"x"}`},
		{name: "null_secret_env", raw: `{"prompt":"x","secret_env":null}`},
		{name: "valid_map", raw: `{"prompt":"x","secret_env":{"TOKEN":"op://vault/item/field"}}`},
		{name: "valid_uppercase_map", raw: `{"prompt":"x","SECRET_ENV":{"TOKEN":"op://vault/item/field"}}`},
	}
	for _, tc := range good {
		t.Run("good_"+tc.name, func(t *testing.T) {
			if err := sharedelegation.CheckSecretEnvArg(json.RawMessage(tc.raw)); err != nil {
				t.Fatalf("CheckSecretEnvArg(%s) = %v, want nil", tc.raw, err)
			}
		})
	}
}

func TestRapidWithoutSecretEnvAndCheckSecretEnvArg(t *testing.T) {
	if testing.Short() {
		t.Skip("property test skipped in -short mode")
	}
	baseKey := "secret_env"
	rapid.Check(t, func(rt *rapid.T) {
		var keyBuilder strings.Builder
		for i := range len(baseKey) {
			c := baseKey[i]
			if c >= 'a' && c <= 'z' && rapid.Bool().Draw(rt, "upper") {
				c -= 'a' - 'A'
			}
			keyBuilder.WriteByte(c)
		}
		key := keyBuilder.String()
		secretVal := "op://vault-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "vault") + "/item/field"
		prompt := "task-" + rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "prompt")
		duplicate := rapid.Bool().Draw(rt, "duplicate")

		var raw string
		if duplicate {
			raw = `{"prompt":` + mustJSON(rt, prompt) + `,"secret_env":null,` + mustJSON(rt, key) + `:{"K":` + mustJSON(rt, secretVal) + `}}`
		} else {
			raw = `{"prompt":` + mustJSON(rt, prompt) + `,` + mustJSON(rt, key) + `:{"K":` + mustJSON(rt, secretVal) + `}}`
		}

		stripped := sharedelegation.WithoutSecretEnv(json.RawMessage(raw))
		if strings.Contains(string(stripped), secretVal) || strings.Contains(strings.ToLower(string(stripped)), "secret_env") {
			rt.Fatalf("WithoutSecretEnv(%s) leaked secret_env: %s", raw, string(stripped))
		}
		var out map[string]any
		if err := json.Unmarshal(stripped, &out); err != nil {
			rt.Fatalf("WithoutSecretEnv returned invalid JSON: %v", err)
		}
		if out["prompt"] != prompt {
			rt.Fatalf("prompt = %v, want %q", out["prompt"], prompt)
		}

		err := sharedelegation.CheckSecretEnvArg(json.RawMessage(raw))
		if duplicate && err == nil {
			rt.Fatalf("CheckSecretEnvArg accepted duplicate secret_env keys: %s", raw)
		}
		if !duplicate && err != nil {
			rt.Fatalf("CheckSecretEnvArg rejected single valid secret_env: %s -> %v", raw, err)
		}
	})
}

func mustJSON(t *rapid.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
