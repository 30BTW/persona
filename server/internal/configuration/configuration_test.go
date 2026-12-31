package configuration

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func example(t *testing.T) Document {
	t.Helper()
	raw, err := os.ReadFile("../../../schema/configuration/all-types.json")
	if err != nil {
		t.Fatal(err)
	}
	var d Document
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSharedUpdateCases(t *testing.T) {
	d := example(t)
	if err := CheckDocument(d); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../schema/configuration/validation-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name        string       `json:"name"`
			Update      Update       `json:"update"`
			Code        string       `json:"code"`
			FieldErrors []FieldError `json:"field_errors"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Cases) == 0 {
		t.Fatalf("empty or invalid shared fixture: %v", err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			err := CheckUpdate(d, c.Update)
			if c.Code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var got *Error
			if !errors.As(err, &got) || got.Code != c.Code || !reflect.DeepEqual(got.FieldErrors, c.FieldErrors) {
				t.Fatalf("got %#v / %v; want %s, %#v", got, err, c.Code, c.FieldErrors)
			}
		})
	}
}

func TestUpdateIsAtomicPartialAndDetached(t *testing.T) {
	d := example(t)
	d.Values["label"] = json.RawMessage(`"Saved label"`)
	u := Update{SchemaVersion: Version, ID: d.ID, Revision: d.Revision, Changes: map[string]json.RawMessage{"compact": []byte("true")}, Reset: []string{"label"}}
	values, err := ApplyUpdate(d, u)
	if err != nil {
		t.Fatal(err)
	}
	if string(values["label"]) != `"Preview"` || string(values["compact"]) != "true" || string(values["interval"]) != "30" {
		t.Fatalf("reset, patch or preservation failed: %v", values)
	}
	if string(d.Values["label"]) != `"Saved label"` || string(d.Values["compact"]) != "false" || d.Revision != "revision-1" {
		t.Fatal("helper mutated the authoritative snapshot")
	}
	values["interval"][0] = '9'
	values["compact"][0] = 'f'
	if string(d.Values["interval"]) != "30" || string(u.Changes["compact"]) != "true" {
		t.Fatal("returned values alias a caller-owned byte slice")
	}
	u.Changes["layout"] = json.RawMessage(`"unavailable"`)
	values, err = ApplyUpdate(d, u)
	if err == nil || values != nil || string(d.Values["compact"]) != "false" {
		t.Fatal("invalid mixed update partially applied")
	}
}

func TestProducerRefusesInvalidDefinitionsAndValues(t *testing.T) {
	for name, mutate := range map[string]func(*Document){
		"unknown kind":                        func(d *Document) { d.Groups[0].Fields[0].Kind = "future" },
		"duplicate id":                        func(d *Document) { d.Groups[0].Fields[1].ID = "compact" },
		"two option types":                    func(d *Document) { d.Groups[0].Fields[1].Number = &NumberOptions{} },
		"wrong option type":                   func(d *Document) { d.Groups[0].Fields[1].Text = nil; d.Groups[0].Fields[1].Number = &NumberOptions{} },
		"bad default":                         func(d *Document) { d.Groups[0].Fields[3].Default = []byte(`"missing"`) },
		"null default":                        func(d *Document) { d.Groups[0].Fields[0].Default = []byte(`null`) },
		"missing effective value":             func(d *Document) { delete(d.Values, "compact") },
		"unknown effective value":             func(d *Document) { d.Values["other"] = []byte(`false`) },
		"wrong effective value":               func(d *Document) { d.Values["compact"] = []byte(`"false"`) },
		"duplicate option":                    func(d *Document) { f := &d.Groups[0].Fields[3]; f.Select.Options[1].Value = f.Select.Options[0].Value },
		"unavailable selection count":         func(d *Document) { n := 4; d.Groups[0].Fields[6].Multiselect.MinSelected = &n },
		"reversed number bounds":              func(d *Document) { n := 200.0; d.Groups[0].Fields[7].Number.Minimum = &n },
		"zero step":                           func(d *Document) { n := 0.0; d.Groups[0].Fields[7].Number.Step = &n },
		"negative length":                     func(d *Document) { n := -1; d.Groups[0].Fields[1].Text.MinLength = &n },
		"disabled reason without restriction": func(d *Document) { d.Groups[0].Fields[0].DisabledReason = "Unavailable" },
		"notice for unknown field":            func(d *Document) { d.Notices["missing"] = Notice{Kind: "warning", Message: "Warning"} },
		"oversize":                            func(d *Document) { d.Description = strings.Repeat("a", MaxBytes) },
	} {
		t.Run(name, func(t *testing.T) {
			d := example(t)
			mutate(&d)
			if err := CheckDocument(d); err == nil {
				t.Fatal("invalid document accepted")
			}
		})
	}
}

func TestEmptyCollectionAndPortableNumber(t *testing.T) {
	if err := CheckDocument(Document{SchemaVersion: 1, ID: "empty", Revision: "1", Title: "No settings", Groups: []Group{}, Values: map[string]json.RawMessage{}}); err != nil {
		t.Fatal(err)
	}
	f := Field{Kind: Number, Number: &NumberOptions{}}
	for _, raw := range []string{"9007199254740991", "-9007199254740991", "0", "0.25"} {
		if code := ValueError(f, []byte(raw)); code != "" {
			t.Fatalf("portable number %s: %s", raw, code)
		}
	}
	for _, raw := range []string{"9007199254740992", "-9007199254740992", "1e100", "null", `"1"`, "NaN"} {
		if code := ValueError(f, []byte(raw)); code == "" {
			t.Fatalf("nonportable number %s accepted", raw)
		}
	}
}

func TestNumberChecksWireRangeAndIntegralityBeforeRounding(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		integer bool
		want    string
	}{
		{"9007199254740991.01", false, "range"},
		{"-9007199254740991.01", false, "range"},
		{"9.00719925474099101e15", false, "range"},
		{"-900719925474099100e-2", true, ""},
		{"0.90071992547409910e16", true, ""},
		{"9007199254740990.99", false, ""},
		{"9007199254740990.99", true, "integer"},
		{"1.00000000000000001", true, "integer"},
		{"30e-1", true, ""},
		{"1e-99999999999999999", true, "integer"},
		{"1e99999999999999999", false, "range"},
		{"-0.0e99999999999999999", true, ""},
	} {
		f := Field{Kind: Number, Number: &NumberOptions{Integer: tc.integer}}
		if code := ValueError(f, json.RawMessage(tc.raw)); code != tc.want {
			t.Errorf("ValueError(%s, integer=%v) = %q; want %q", tc.raw, tc.integer, code, tc.want)
		}
	}
}

func floatPtr(v float64) *float64 { return &v }

func TestNumberBoundsCompareExactDecimals(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		opts NumberOptions
		want string
	}{
		{"just below integer minimum", "4.9999999999999999", NumberOptions{Minimum: floatPtr(5)}, "minimum"},
		{"just above integer maximum", "120.000000000000005", NumberOptions{Maximum: floatPtr(120)}, "maximum"},
		{"just below decimal minimum", "0.0999999999999999999", NumberOptions{Minimum: floatPtr(0.1)}, "minimum"},
		{"just above decimal maximum", "0.1000000000000000001", NumberOptions{Maximum: floatPtr(0.1)}, "maximum"},
		{"exact decimal bound match", "0.1", NumberOptions{Minimum: floatPtr(0.1), Maximum: floatPtr(0.1)}, ""},
		{"tiny positive inside [0,1]", "1e-400", NumberOptions{Minimum: floatPtr(0), Maximum: floatPtr(1)}, ""},
		{"tiny negative below zero minimum", "-1e-400", NumberOptions{Minimum: floatPtr(0), Maximum: floatPtr(1)}, "minimum"},
		{"tiny positive above zero maximum", "1e-400", NumberOptions{Maximum: floatPtr(0)}, "maximum"},
		{"huge negative exponent below zero minimum", "-1e-99999999999999999", NumberOptions{Minimum: floatPtr(0)}, "minimum"},
		{"huge negative exponent above zero maximum", "1e-99999999999999999", NumberOptions{Maximum: floatPtr(0)}, "maximum"},
		{"signed zero satisfies [0,0] integer", "-0.0e999999", NumberOptions{Integer: true, Minimum: floatPtr(0), Maximum: floatPtr(0)}, ""},
		{"non-finite NaN minimum fails closed", "1", NumberOptions{Minimum: floatPtr(math.NaN())}, "range"},
		{"non-finite +Inf maximum fails closed", "1", NumberOptions{Maximum: floatPtr(math.Inf(1))}, "range"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Field{Kind: Number, Number: &tc.opts}
			if got := ValueError(f, json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("ValueError(%s, %+v) = %q, want %q", tc.raw, tc.opts, got, tc.want)
			}
		})
	}
}

func TestNumberValidationMatchesExactRationalOracle(t *testing.T) {
	maxRat := big.NewRat(maxNumber, 1)
	negMaxRat := big.NewRat(-maxNumber, 1)
	canonicalBoundRat := func(v float64) *big.Rat {
		r, ok := new(big.Rat).SetString(strconv.FormatFloat(v, 'e', -1, 64))
		if !ok {
			t.Fatalf("invalid float64 bound %v", v)
		}
		return r
	}

	rapid.Check(t, func(rt *rapid.T) {
		integer := rapid.Bool().Draw(rt, "integer")
		hasMin := rapid.Bool().Draw(rt, "hasMin")
		hasMax := rapid.Bool().Draw(rt, "hasMax")

		bounds := []float64{-9007199254740991, -120, -5.5, -0.1, 0, 0.1, 5, 10, 120, 9007199254740991}
		opts := NumberOptions{Integer: integer}
		var minRat, maxRatBound *big.Rat
		if hasMin {
			v := rapid.SampledFrom(bounds).Draw(rt, "min")
			opts.Minimum = &v
			minRat = canonicalBoundRat(v)
		}
		if hasMax {
			v := rapid.SampledFrom(bounds).Draw(rt, "max")
			opts.Maximum = &v
			maxRatBound = canonicalBoundRat(v)
		}

		// Generate both arbitrary scientific decimals and near-bound perturbations.
		var token string
		switch rapid.IntRange(0, 2).Draw(rt, "kind") {
		case 0:
			sign := ""
			if rapid.Bool().Draw(rt, "neg") {
				sign = "-"
			}
			whole := fmt.Sprintf("%d", rapid.IntRange(0, 999999).Draw(rt, "whole"))
			frac := ""
			if rapid.Bool().Draw(rt, "hasFrac") {
				frac = "." + fmt.Sprintf("%0*d", rapid.IntRange(1, 6).Draw(rt, "fracLen"), rapid.IntRange(0, 999999).Draw(rt, "fracVal"))
			}
			exp := ""
			if rapid.Bool().Draw(rt, "hasExp") {
				exp = fmt.Sprintf("e%d", rapid.IntRange(-25, 25).Draw(rt, "expVal"))
			}
			token = sign + whole + frac + exp
		case 1:
			// Near a chosen bound within 10^-20 (below float64 ULP).
			base := rapid.SampledFrom(bounds).Draw(rt, "anchor")
			delta := rapid.SampledFrom([]string{"-1e-20", "0", "1e-20", "-1", "1"}).Draw(rt, "delta")
			baseRat := canonicalBoundRat(base)
			dRat, _ := new(big.Rat).SetString(delta)
			sum := new(big.Rat).Add(baseRat, dRat)
			token = sum.FloatString(20)
			if rapid.Bool().Draw(rt, "trimZeros") {
				token = strings.TrimRight(strings.TrimRight(token, "0"), ".")
			}
		default:
			token = rapid.SampledFrom([]string{
				"0", "-0", "-0.0", "1e-400", "-1e-400",
				"9007199254740991", "-9007199254740991",
				"9007199254740991.00000000000000000001",
				"-9007199254740991.00000000000000000001",
				"9007199254740992", "-9007199254740992",
			}).Draw(rt, "edge")
		}

		rat, ok := new(big.Rat).SetString(token)
		if !ok {
			rt.Fatalf("generated invalid decimal %q", token)
		}
		want := ""
		switch {
		case rat.Cmp(maxRat) > 0 || rat.Cmp(negMaxRat) < 0:
			want = "range"
		case integer && !rat.IsInt():
			want = "integer"
		case minRat != nil && rat.Cmp(minRat) < 0:
			want = "minimum"
		case maxRatBound != nil && rat.Cmp(maxRatBound) > 0:
			want = "maximum"
		}
		got := ValueError(Field{Kind: Number, Number: &opts}, json.RawMessage(token))
		if got != want {
			rt.Fatalf("ValueError(%q, %+v) = %q, want %q", token, opts, got, want)
		}
	})
}
