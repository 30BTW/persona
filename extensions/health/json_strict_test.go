package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"pgregory.net/rapid"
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

func TestStrictJSONRejectsLoneUTF16SurrogatesAndAcceptsPairs(t *testing.T) {
	invalidCases := map[string]string{
		"lone high value":        `{"name":"\uD800"}`,
		"lone low value":         `{"name":"\uDC00"}`,
		"lone high lowercase":    `{"name":"ok\udbff"}`,
		"high followed by ascii": `{"name":"\uD800\u0041"}`,
		"two highs":              `{"name":"\uD800\uD801"}`,
		"reversed pair":          `{"name":"\uDC00\uD800"}`,
		"lone surrogate in key":  `{"\uD800":"x"}`,
		"escaped backslash+lone": `{"name":"\\\uD800"}`,
	}
	for name, raw := range invalidCases {
		t.Run(name, func(t *testing.T) {
			var dst strictJSONTestTarget
			if err := strictJSONDecode([]byte(raw), &dst, strictJSONOptions{}); err == nil {
				t.Fatalf("strictJSONDecode accepted %s: %+v", raw, dst)
			}
			if err := strictJSONDecodeFirst([]byte(raw), &dst, strictJSONOptions{}); err == nil {
				t.Fatalf("strictJSONDecodeFirst accepted %s: %+v", raw, dst)
			}
			if err := strictJSONDecodeEnvelope([]byte(raw), &dst, strictJSONDefaultMaxBytes); err == nil {
				t.Fatalf("strictJSONDecodeEnvelope accepted %s: %+v", raw, dst)
			}
			if err := strictJSONValidateObject([]byte(raw), strictJSONDefaultMaxBytes); err == nil {
				t.Fatalf("strictJSONValidateObject accepted %s", raw)
			}
		})
	}

	validCases := map[string]string{
		"valid surrogate pair emoji": `{"name":"water \uD83D\uDCA7"}`,
		"escaped literal backslash":  `{"name":"\\uD800"}`,
		"double escaped backslash":   `{"name":"\\\\uDC00"}`,
		"trailing ignored in first":  `{"name":"ok"}{"name":"\uD800"}`,
	}
	for name, raw := range validCases {
		t.Run(name, func(t *testing.T) {
			var dst strictJSONTestTarget
			if name == "trailing ignored in first" {
				if err := strictJSONDecodeFirst([]byte(raw), &dst, strictJSONOptions{}); err != nil {
					t.Fatalf("strictJSONDecodeFirst rejected valid first value: %v", err)
				}
				return
			}
			if err := strictJSONDecode([]byte(raw), &dst, strictJSONOptions{}); err != nil {
				t.Fatalf("strictJSONDecode rejected valid %s: %v", raw, err)
			}
		})
	}
}

func TestStrictJSONEnvelopeRejectsOversizedNull(t *testing.T) {
	raw := []byte(strings.Repeat(" ", 128) + "null")
	var dst strictJSONTestTarget
	if err := strictJSONDecodeEnvelope(raw, &dst, 64); err == nil {
		t.Fatal("oversized padded null accepted by strictJSONDecodeEnvelope")
	}
}

func TestCompatImportWaterRejectsStrictJSONViolations(t *testing.T) {
	env := newCompatTestEnv(t)
	handler := env.svc.compatHTTP()
	headers := map[string]string{"X-Health-Water-Storage-Key": "water-test-key"}

	cases := map[string]string{
		"duplicate key in raw state": `{"records":[{"id":"a","at":"2026-12-20T10:00:00Z","ml":200}],"records":[]}`,
		"case fold key in raw state": `{"records":[{"id":"a","at":"2026-12-20T10:00:00Z","ml":200}],"Records":[]}`,
		"lone surrogate in envelope": `{"state":{"records":[{"id":"\uD800","at":"2026-12-20T10:00:00Z","ml":200}]}}`,
		"duplicate key in envelope":  `{"state":{"records":[]},"state":{"records":[{"id":"a","at":"2026-12-20T10:00:00Z","ml":200}]}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := compatTestRequest(t, handler, http.MethodPost, compatImportPath, body, headers)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestStrictJSONSurrogateRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.StringMatching(`[a-zA-Z0-9 _\\]{0,16}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[a-zA-Z0-9 _]{0,16}`).Draw(rt, "suffix")
		quotedPrefix, _ := json.Marshal(prefix)
		quotedSuffix, _ := json.Marshal(suffix)
		innerPrefix := string(quotedPrefix[1 : len(quotedPrefix)-1])
		innerSuffix := string(quotedSuffix[1 : len(quotedSuffix)-1])

		valid := rapid.Bool().Draw(rt, "valid")
		var esc string
		if valid {
			high := rapid.IntRange(0xD800, 0xDBFF).Draw(rt, "high")
			low := rapid.IntRange(0xDC00, 0xDFFF).Draw(rt, "low")
			esc = fmt.Sprintf(`\u%04X\u%04X`, high, low)
		} else {
			lone := rapid.IntRange(0xD800, 0xDFFF).Draw(rt, "lone")
			esc = fmt.Sprintf(`\u%04X`, lone)
		}
		raw := []byte(`{"name":"` + innerPrefix + esc + innerSuffix + `"}`)
		var dst strictJSONTestTarget
		err := strictJSONDecode(raw, &dst, strictJSONOptions{})
		if valid && err != nil {
			rt.Fatalf("valid surrogate pair rejected for %s: %v", raw, err)
		}
		if !valid && err == nil {
			rt.Fatalf("lone surrogate accepted for %s: %+v", raw, dst)
		}
	})
}
