package extmgr

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestAuthorizeNodeParamsStripsCaseInsensitiveQuietAndRejectsNull(t *testing.T) {
	for _, key := range []string{"quiet", "Quiet", "QUIET", "qUiEt"} {
		t.Run("strip_"+key, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				key:         true,
				"within_ms": 19500,
			})
			if err != nil {
				t.Fatal(err)
			}
			cleaned, err := authorizeNodeParams(raw)
			if err != nil {
				t.Fatalf("authorizeNodeParams(%s): %v", raw, err)
			}
			var decoded struct {
				Quiet    bool  `json:"quiet"`
				WithinMS int64 `json:"within_ms"`
			}
			if err := json.Unmarshal(cleaned, &decoded); err != nil {
				t.Fatalf("unmarshal cleaned %s: %v", cleaned, err)
			}
			if decoded.Quiet {
				t.Fatalf("quiet key %q bypassed authorizeNodeParams: cleaned=%s", key, cleaned)
			}
			if decoded.WithinMS != 19500 {
				t.Fatalf("within_ms = %d, want 19500 (cleaned=%s)", decoded.WithinMS, cleaned)
			}
		})
	}

	for _, nonObj := range []string{"null", "[]", "true", "123", `"quiet"`} {
		t.Run("reject_"+nonObj, func(t *testing.T) {
			if out, err := authorizeNodeParams(json.RawMessage(nonObj)); err == nil {
				t.Fatalf("authorizeNodeParams(%s) accepted non-object as %s", nonObj, out)
			}
		})
	}
}

func TestRapidAuthorizeNodeParamsNeverDecodesQuiet(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		obj := map[string]any{}
		// Generate mixed-case quiet keys alongside legitimate extra fields.
		nQuiet := rapid.IntRange(0, 3).Draw(rt, "nQuiet")
		base := "quiet"
		for range nQuiet {
			var b strings.Builder
			for i := 0; i < len(base); i++ {
				ch := base[i]
				if rapid.Bool().Draw(rt, "upper") {
					ch -= 'a' - 'A'
				}
				b.WriteByte(ch)
			}
			obj[b.String()] = true
		}
		withinMS := rapid.Int64Range(0, 60000).Draw(rt, "within_ms")
		obj["within_ms"] = withinMS
		extraKey := rapid.StringMatching(`[a-z]{1,8}`).Filter(func(s string) bool {
			return !strings.EqualFold(s, "quiet") && s != "within_ms"
		}).Draw(rt, "extraKey")
		extraVal := rapid.StringMatching(`[a-z0-9_-]{0,16}`).Draw(rt, "extraVal")
		obj[extraKey] = extraVal

		raw, err := json.Marshal(obj)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		cleaned, err := authorizeNodeParams(raw)
		if err != nil {
			rt.Fatalf("authorizeNodeParams(%s): %v", raw, err)
		}

		// Go encoding/json matches struct tags case-insensitively; Quiet must remain false.
		var decoded struct {
			Quiet    bool  `json:"quiet"`
			WithinMS int64 `json:"within_ms"`
		}
		if err := json.Unmarshal(cleaned, &decoded); err != nil {
			rt.Fatalf("unmarshal cleaned %s: %v", cleaned, err)
		}
		if decoded.Quiet {
			rt.Fatalf("Quiet decoded as true from %s (input %s)", cleaned, raw)
		}
		if decoded.WithinMS != withinMS {
			rt.Fatalf("within_ms = %d, want %d", decoded.WithinMS, withinMS)
		}
		var outMap map[string]any
		if err := json.Unmarshal(cleaned, &outMap); err != nil {
			rt.Fatalf("unmarshal map %s: %v", cleaned, err)
		}
		for k := range outMap {
			if strings.EqualFold(k, "quiet") {
				rt.Fatalf("quiet-like key %q survived in %s", k, cleaned)
			}
		}
		if outMap[extraKey] != extraVal {
			rt.Fatalf("extra field %q = %v, want %q", extraKey, outMap[extraKey], extraVal)
		}
	})
}
