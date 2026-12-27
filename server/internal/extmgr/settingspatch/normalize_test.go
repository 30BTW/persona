package settingspatch

import (
	"encoding/json"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestRapidNormalizeSavedConfigNumberSpellingsByteEqual checks that the same
// configuration written with different number spellings normalizes to identical
// bytes: a stored 5e-1 reads back as 0.5 after a JSONB restart.
func TestRapidNormalizeSavedConfigNumberSpellingsByteEqual(t *testing.T) {
	schema := &extension.Schema{Fields: []extension.Field{
		{Name: "ratio", Type: "number"},
		{Name: "count", Type: "integer"},
	}}
	rapid.Check(t, func(rt *rapid.T) {
		whole := rapid.IntRange(0, 9).Draw(rt, "whole")
		frac := rapid.IntRange(1, 999).Draw(rt, "frac")
		decimal := itoa(whole) + "." + pad3(frac)
		canonical, err := proto.CanonicalJSON(json.RawMessage(`{"ratio":` + decimal + `,"count":100}`))
		if err != nil {
			rt.Fatal(err)
		}
		first, err := NormalizeSavedConfig(schema,
			json.RawMessage(`{"ratio":`+decimal+`,"count":100}`))
		if err != nil {
			rt.Fatal(err)
		}
		second, err := NormalizeSavedConfig(schema, canonical)
		if err != nil {
			rt.Fatal(err)
		}
		a, _ := json.Marshal(first)
		b, _ := json.Marshal(second)
		if string(a) != string(b) {
			rt.Fatalf("spellings differ:\n%s (%s)\n%s (%s)", a, decimal, b, canonical)
		}
	})
}

func pad3(n int) string {
	switch {
	case n < 10:
		return "00" + itoa(n)
	case n < 100:
		return "0" + itoa(n)
	default:
		return itoa(n)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
