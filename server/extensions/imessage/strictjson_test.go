package imessage

import (
	"errors"
	"strings"
	"testing"
	"unicode"
)

func TestFoldRuneMatchesAllUnicodeSimpleFoldOrbits(t *testing.T) {
	// Every rune in the same unicode.SimpleFold orbit must canonicalize to the exact same rune,
	// matching Go's strings.EqualFold / encoding/json struct field folding.
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		f := unicode.SimpleFold(r)
		if f == r {
			continue
		}
		want := strictFoldRune(r)
		if !strings.EqualFold(string(r), string(f)) {
			t.Fatalf("unicode.SimpleFold(%U)=%U disagrees with strings.EqualFold", r, f)
		}
		if got := strictFoldRune(f); got != want {
			t.Fatalf("strictFoldRune(%U)=%U != strictFoldRune(%U)=%U", f, got, r, want)
		}
	}

	// Spot-check classic encoding/json shadowing pairs that strings.ToLower misses.
	for _, pair := range [][2]string{
		{"s", "\u017f"},           // Latin small letter long s
		{"k", "\u212a"},           // Kelvin sign
		{"\u03bc", "\u00b5"},      // Greek small letter mu vs micro sign
		{"\u03c3", "\u03c2"},      // Greek small letter sigma vs final sigma
		{"keep", "\u212aeep"},     // Kelvin sign in "keep"
		{"source", "\u017fource"}, // long s in "source"
	} {
		if strictFoldKey(pair[0]) != strictFoldKey(pair[1]) {
			t.Errorf("strictFoldKey(%q)=%q != strictFoldKey(%q)=%q", pair[0], strictFoldKey(pair[0]), pair[1], strictFoldKey(pair[1]))
		}
	}
}

func TestValidateAndDecodeObject(t *testing.T) {
	strictOpts := strictOptions{
		AllowEmpty:      true,
		AllowUnknown:    false,
		AllowedTopLevel: []string{"chat", "limit", "before"},
	}
	envelopeOpts := strictOptions{
		AllowEmpty:      true,
		AllowUnknown:    true,
		AllowedTopLevel: []string{"contribution", "source", "machine", "keep"},
	}

	t.Run("accepts valid strict and additive objects", func(t *testing.T) {
		var dst struct {
			Chat  string `json:"chat"`
			Limit int    `json:"limit"`
		}
		if err := strictDecodeObject([]byte(`{"chat":"imessage-0123456789ab","limit":5}`), &dst, strictOpts); err != nil {
			t.Fatalf("valid strict object rejected: %v", err)
		}
		if dst.Chat != "imessage-0123456789ab" || dst.Limit != 5 {
			t.Fatalf("decoded = %+v", dst)
		}
		if err := strictValidateObject([]byte(`{"contribution":"imessage","future":{"nested":[1,{"a":2}]}}`), envelopeOpts); err != nil {
			t.Fatalf("valid additive envelope rejected: %v", err)
		}
		if err := strictValidateObject([]byte("   "), strictOpts); err != nil {
			t.Fatalf("empty input rejected with AllowEmpty: %v", err)
		}
		nullOpts := strictOptions{AllowEmpty: true, AllowNull: true, AllowUnknown: true}
		for _, raw := range []string{"null", "  \t\nnull\r\n "} {
			var zero struct {
				ID string `json:"id"`
			}
			if err := strictDecodeObject([]byte(raw), &zero, nullOpts); err != nil {
				t.Fatalf("strictDecodeObject(%q) with AllowNull rejected: %v", raw, err)
			}
			if zero.ID != "" {
				t.Fatalf("strictDecodeObject(%q) mutated zero struct: %+v", raw, zero)
			}
		}
	})

	t.Run("rejects malformed non-object duplicate folded and trailing payloads", func(t *testing.T) {
		nullOpts := strictOptions{AllowEmpty: true, AllowNull: true, AllowUnknown: true}
		cases := []struct {
			name string
			raw  string
			opts strictOptions
			want error
		}{
			{"null", `null`, strictOpts, strictErrNotObject},
			{"null trailing scalar with AllowNull", `null 1`, nullOpts, strictErrTrailingToken},
			{"null trailing object with AllowNull", `null {}`, nullOpts, strictErrTrailingToken},
			{"null trailing null with AllowNull", `null null`, nullOpts, strictErrTrailingToken},
			{"uppercase NULL with AllowNull", `NULL`, nullOpts, strictErrInvalidJSON},
			{"invalid utf8 with AllowNull", "\xffnull", nullOpts, strictErrInvalidJSON},
			{"oversized padded null with AllowNull", strings.Repeat(" ", 40) + "null", strictOptions{MaxBytes: 32, AllowNull: true}, strictErrTooLarge},
			{"array with AllowNull", `[1,2]`, nullOpts, strictErrNotObject},
			{"array", `[1,2]`, strictOpts, strictErrNotObject},
			{"string", `"hello"`, strictOpts, strictErrNotObject},
			{"empty disallowed", `   `, strictOptions{AllowEmpty: false}, strictErrNotObject},
			{"trailing object", `{"limit":1} {}`, strictOpts, strictErrTrailingToken},
			{"trailing scalar", `{"limit":1} 2`, strictOpts, strictErrTrailingToken},
			{"exact duplicate", `{"limit":1,"limit":2}`, strictOpts, strictErrDuplicateKey},
			{"case duplicate", `{"limit":1,"Limit":2}`, strictOpts, strictErrDuplicateKey},
			{"unicode fold duplicate kelvin", `{"keep":"contacts","\u212aeep":""}`, envelopeOpts, strictErrDuplicateKey},
			{"unicode fold duplicate long s", `{"source":"a","\u017fource":"b"}`, envelopeOpts, strictErrDuplicateKey},
			{"nested unicode fold duplicate", `{"contribution":"imessage","extra":{"s":1,"\u017f":2}}`, envelopeOpts, strictErrDuplicateKey},
			{"non-canonical known key strict", `{"Chat":"imessage-0123456789ab"}`, strictOpts, strictErrNonCanonicalKey},
			{"non-canonical known key envelope", `{"\u212aeep":"contacts"}`, envelopeOpts, strictErrNonCanonicalKey},
			{"non-canonical source envelope", `{"\u017fource":"imessage"}`, envelopeOpts, strictErrNonCanonicalKey},
			{"unknown field strict", `{"limit":1,"query":"x"}`, strictOpts, strictErrUnknownField},
			{"invalid utf8", "{\"chat\":\"\xff\"}", strictOpts, strictErrInvalidJSON},
			{"excessive depth", strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70), envelopeOpts, strictErrInvalidJSON},
			{"too large", `{"chat":"` + strings.Repeat("a", 64) + `"}`, strictOptions{MaxBytes: 32, AllowedTopLevel: []string{"chat"}}, strictErrTooLarge},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := strictValidateObject([]byte(tc.raw), tc.opts)
				if !errors.Is(err, tc.want) {
					t.Fatalf("strictValidateObject(%q) = %v, want %v", tc.raw, err, tc.want)
				}
			})
		}
	})
}
