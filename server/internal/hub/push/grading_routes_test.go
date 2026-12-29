package push

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode"

	"pgregory.net/rapid"
)

func TestCheckUniqueObjectKeysRejectsUnicodeSimpleFoldCollisions(t *testing.T) {
	// Verify that encoding/json itself folds U+017F (long s) onto ASCII 's' struct fields,
	// demonstrating that strings.ToLower misses real JSON field collisions.
	var probe struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal([]byte(`{"source":"first","\u017fource":"second"}`), &probe); err != nil {
		t.Fatalf("unexpected json.Unmarshal error: %v", err)
	}
	if probe.Source != "second" {
		t.Fatalf("expected encoding/json to fold U+017F onto 's', got %q", probe.Source)
	}

	colliding := []struct {
		name string
		raw  string
	}{
		{name: "long_s_top_level", raw: `{"source":"first","\u017fource":"second"}`},
		{name: "long_s_actions", raw: `{"actions":{},"action\u017f":{}}`},
		{name: "long_s_nested_in_object", raw: `{"outer":{"items":1,"item\u017f":2}}`},
		{name: "long_s_nested_in_array", raw: `{"list":[{"status":"ok","\u017ftatus":"bad"}]}`},
		{name: "kelvin_sign_and_k", raw: `{"key":1,"\u212aey":2}`},
		{name: "greek_final_sigma_and_sigma", raw: `{"\u03c2":1,"\u03c3":2}`},
		{name: "micro_sign_and_greek_mu", raw: `{"\u00b5":1,"\u03bc":2}`},
		{name: "ascii_case_collision", raw: `{"Source":1,"source":2}`},
	}
	for _, tc := range colliding {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckUniqueObjectKeys([]byte(tc.raw)); err == nil {
				t.Fatalf("CheckUniqueObjectKeys(%s) = nil, want duplicate key error", tc.raw)
			}
		})
	}

	valid := []string{
		`{}`,
		`{"source":"ok","actions":{"P0":"push","P1":"hold"}}`,
		`{"nested":[{"key":1},{"key":2}],"key":3}`,
	}
	for _, raw := range valid {
		if err := CheckUniqueObjectKeys([]byte(raw)); err != nil {
			t.Fatalf("CheckUniqueObjectKeys(%s) = %v, want nil", raw, err)
		}
	}
}

func TestCheckUniqueObjectKeysMatchesEqualFoldProperties(t *testing.T) {
	// Exhaustive check: every rune in Unicode that folds to another rune must collide
	// under CheckUniqueObjectKeys with every other rune in its SimpleFold cycle.
	for r := rune(0); r <= unicode.MaxRune; r++ {
		f := unicode.SimpleFold(r)
		if f == r {
			continue
		}
		a, _ := json.Marshal(string(r))
		b, _ := json.Marshal(string(f))
		raw := append(append(append([]byte{'{'}, a...), []byte(":1,")...), b...)
		raw = append(raw, []byte(":2}")...)
		if err := CheckUniqueObjectKeys(raw); err == nil {
			t.Fatalf("SimpleFold pair U+%04X and U+%04X did not collide in CheckUniqueObjectKeys", r, f)
		}
	}

	alphabet := []rune{'s', 'S', '\u017f', 'k', 'K', '\u212a', 'a', 'A', '\u03c2', '\u03c3', '\u03a3', '\u00b5', '\u03bc', '\u039c', '1'}
	rapid.Check(t, func(rt *rapid.T) {
		drawKey := func(label string) string {
			n := rapid.IntRange(1, 5).Draw(rt, label+"_len")
			runes := make([]rune, n)
			for i := range runes {
				runes[i] = rapid.SampledFrom(alphabet).Draw(rt, label+"_ch")
			}
			return string(runes)
		}
		k1 := drawKey("k1")
		k2 := drawKey("k2")
		k1JSON, _ := json.Marshal(k1)
		k2JSON, _ := json.Marshal(k2)
		raw := []byte("{" + string(k1JSON) + ":1," + string(k2JSON) + ":2}")
		if rapid.Bool().Draw(rt, "nested") {
			raw = []byte(`{"outer":[` + string(raw) + `]}`)
		}
		err := CheckUniqueObjectKeys(raw)
		wantErr := strings.EqualFold(k1, k2)
		if (err != nil) != wantErr {
			rt.Fatalf("CheckUniqueObjectKeys(k1=%q, k2=%q) err=%v, wantErr=%t (EqualFold=%t)", k1, k2, err, wantErr, wantErr)
		}
	})
}
