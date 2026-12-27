package main

import (
	"strings"
	"testing"
)

type strictJSONTestTarget struct {
	Amount int    `json:"amount"`
	Name   string `json:"name"`
}

func TestStrictJSONRejectsDuplicateAndFoldKeys(t *testing.T) {
	cases := map[string]string{
		"exact duplicate": `{"amount":1,"amount":2}`,
		"case fold":       `{"amount":1,"Amount":2}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			var dst strictJSONTestTarget
			if err := strictJSONDecode([]byte(raw), &dst, strictJSONOptions{ExactKeys: true}); err == nil {
				t.Fatalf("duplicate key accepted: %+v", dst)
			}
		})
	}
}

func TestStrictJSONRejectsInvalidUTF8(t *testing.T) {
	var dst strictJSONTestTarget
	if err := strictJSONDecode([]byte("{\"name\":\"bad\xff\"}"), &dst, strictJSONOptions{}); err == nil {
		t.Fatalf("invalid UTF-8 accepted: %+v", dst)
	}
}

func TestStrictJSONRejectsDepthAndTrailing(t *testing.T) {
	deep := `{"name":"x","nested":` + strings.Repeat(`{"a":`, 200) + `1` + strings.Repeat(`}`, 200) + `}`
	var dst strictJSONTestTarget
	if err := strictJSONDecode([]byte(deep), &dst, strictJSONOptions{MaxDepth: 16}); err == nil {
		t.Fatal("deep nesting accepted")
	}
	if err := strictJSONDecode([]byte(`{"amount":1}{"amount":2}`), &dst, strictJSONOptions{}); err == nil {
		t.Fatal("trailing JSON value accepted")
	}
}

func TestStrictJSONExactKeys(t *testing.T) {
	var dst strictJSONTestTarget
	if err := strictJSONDecode([]byte(`{"Amount":1,"Name":"x"}`), &dst, strictJSONOptions{ExactKeys: true}); err == nil {
		t.Fatalf("case-variant keys accepted: %+v", dst)
	}
	if err := strictJSONDecode([]byte(`{"amount":1,"name":"x","extra":true}`), &dst, strictJSONOptions{
		ExactKeys: true, DisallowUnknownFields: true,
	}); err == nil {
		t.Fatal("unknown key accepted under exact mode")
	}
}

func TestStrictJSONEnvelope(t *testing.T) {
	var dst strictJSONTestTarget
	if err := strictJSONDecodeEnvelope([]byte(`{"amount":1,"name":"x","host_added":true}`), &dst, strictJSONDefaultMaxBytes); err != nil {
		t.Fatalf("additive field rejected: %v", err)
	}
	for _, raw := range []string{"", "   ", "null"} {
		dst = strictJSONTestTarget{}
		if err := strictJSONDecodeEnvelope([]byte(raw), &dst, strictJSONDefaultMaxBytes); err != nil {
			t.Fatalf("envelope %q rejected: %v", raw, err)
		}
	}
	if err := strictJSONDecodeEnvelope([]byte(`{"Amount":1}`), &dst, strictJSONDefaultMaxBytes); err == nil {
		t.Fatal("envelope case variant accepted")
	}
}

func TestStrictJSONFirstValue(t *testing.T) {
	var dst strictJSONTestTarget
	if err := strictJSONDecodeFirst([]byte(`{"amount":1,"name":"x"}{"amount":9}`), &dst, strictJSONOptions{}); err != nil {
		t.Fatalf("first-value decode failed: %v", err)
	}
	if dst.Amount != 1 {
		t.Fatalf("amount=%d, want first value 1", dst.Amount)
	}
}

func TestStrictJSONSizeBoundAndValidate(t *testing.T) {
	raw := []byte(`{"name":"` + strings.Repeat("x", 1024) + `"}`)
	if err := strictJSONDecode(raw, &strictJSONTestTarget{}, strictJSONOptions{MaxBytes: 64}); err == nil {
		t.Fatal("oversized payload accepted")
	}
	if err := strictJSONValidateObject([]byte(`{"amount":1,"amount":2}`), strictJSONDefaultMaxBytes); err == nil {
		t.Fatal("validator accepted duplicate keys")
	}
}
