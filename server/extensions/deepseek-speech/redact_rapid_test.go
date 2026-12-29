package deepseekspeech

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func drawSafeSecretFragment(rt *rapid.T, label string) string {
	return rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, label)
}

func TestRapidUpstreamErrorRedactsBefore200RuneCut(t *testing.T) {
	var (
		jsonStraddleCases  int
		plainStraddleCases int
		opaqueStraddle     int
		proxyStraddleCases int
	)
	rapid.Check(t, func(rt *rapid.T) {
		head := "hd" + drawSafeSecretFragment(rt, "head")
		tail := "tl" + drawSafeSecretFragment(rt, "tail")
		delim := rapid.SampledFrom([]string{"&", ",", ";", ")", "]"}).Draw(rt, "delim")
		key := head + delim + tail
		param := rapid.SampledFrom([]string{"api_key", "token", "key", "signature"}).Draw(rt, "param")
		urlBase := "https://example.com/v1?" + param + "="

		// Choose prefix length so the delimiter + first part of tail falls before
		// rune 200 while the remainder of tail extends past rune 200.
		tailPrefixLen := rapid.IntRange(3, len(tail)-1).Draw(rt, "tail_prefix_len")
		tailPrefix := tail[:tailPrefixLen]
		padLen := 200 - len(urlBase) - len(head) - len(delim) - tailPrefixLen
		if padLen < 0 {
			padLen = 0
		}
		pad := strings.Repeat("x", padLen)
		rawMsg := pad + urlBase + key

		// 1. JSON upstream error body straddling 200-rune cutoff.
		jsonBody := fmt.Sprintf(`{"error":{"message":%q}}`, rawMsg)
		gotJSON := readErrorMessage(strings.NewReader(jsonBody), key)
		if strings.Contains(gotJSON, key) || strings.Contains(gotJSON, tailPrefix) || strings.Contains(gotJSON, head) {
			rt.Fatalf("readErrorMessage(JSON) leaked straddling key: key=%q tailPrefix=%q out=%q", key, tailPrefix, gotJSON)
		}
		jsonStraddleCases++

		// 2. Plain-text upstream error body straddling 200-rune cutoff.
		gotPlain := readErrorMessage(strings.NewReader(rawMsg), key)
		if strings.Contains(gotPlain, key) || strings.Contains(gotPlain, tailPrefix) || strings.Contains(gotPlain, head) {
			rt.Fatalf("readErrorMessage(plain) leaked straddling key: key=%q tailPrefix=%q out=%q", key, tailPrefix, gotPlain)
		}
		plainStraddleCases++

		// 3. Opaque key (no URL/header context) straddling 200-rune cutoff via *failure + redactErrorWith.
		opaquePad := strings.Repeat("y", 200-len(head)-len(delim)-tailPrefixLen)
		opaqueBody := fmt.Sprintf(`{"detail":%q}`, opaquePad+key)
		gotOpaque := readErrorMessage(strings.NewReader(opaqueBody), key)
		if strings.Contains(gotOpaque, head) || strings.Contains(gotOpaque, tailPrefix) {
			rt.Fatalf("readErrorMessage(opaque) leaked straddling key: key=%q out=%q", key, gotOpaque)
		}
		pl := newPlugin(settingsForm{}, key, "en", nil)
		f := &failure{service: serviceASR, kind: failForbidden, status: http.StatusUnauthorized, msg: opaquePad + key}
		gotDirect := pl.redactErrorWith(f, "other_"+head)
		if strings.Contains(gotDirect, head) || strings.Contains(gotDirect, tailPrefix) {
			rt.Fatalf("redactErrorWith leaked straddling opaque key: key=%q out=%q", key, gotDirect)
		}
		opaqueStraddle++

		// 4. URL userinfo straddling 200-rune cutoff in *failure.msg.
		userURL := "https://user:" + head + tail + "@198.51.100.50/v1"
		userPad := strings.Repeat("z", 200-len("https://user:")-len(head)-2)
		gotUser := (&failure{service: serviceTTS, kind: failNetwork, msg: userPad + userURL}).Error()
		if strings.Contains(gotUser, head) {
			rt.Fatalf("failure.Error leaked straddling URL userinfo: head=%q out=%q", head, gotUser)
		}
		proxyStraddleCases++
	})
	minChecks := 100
	if testing.Short() {
		minChecks = 20
	}
	if jsonStraddleCases < minChecks || plainStraddleCases < minChecks || opaqueStraddle < minChecks || proxyStraddleCases < minChecks {
		t.Fatalf("anti-vacuity: json=%d plain=%d opaque=%d proxy=%d",
			jsonStraddleCases, plainStraddleCases, opaqueStraddle, proxyStraddleCases)
	}
}

func TestRapidClassifyBeforeRedaction(t *testing.T) {
	var (
		sttEnvelopeCases int
		ttsContentCases  int
	)
	rapid.Check(t, func(rt *rapid.T) {
		head := "hd" + drawSafeSecretFragment(rt, "head")
		tail := "tl" + drawSafeSecretFragment(rt, "tail")
		delim := rapid.SampledFrom([]string{"&", ",", ";", ")", "]"}).Draw(rt, "delim")
		key := head + delim + tail
		phrase := rapid.SampledFrom([]string{
			"Basic authentication failed",
			"Bearer unauthorized",
			"Token authentication rejected",
			"Basic unauthorized",
		}).Draw(rt, "auth_phrase")
		status := rapid.SampledFrom([]int{
			http.StatusOK,
			http.StatusBadRequest,
			http.StatusProxyAuthRequired,
			http.StatusUnprocessableEntity,
			http.StatusInternalServerError,
		}).Draw(rt, "status")

		urlBase := "https://example.com/v1?api_key="
		tailPrefixLen := rapid.IntRange(3, len(tail)-1).Draw(rt, "tail_prefix_len")
		tailPrefix := tail[:tailPrefixLen]
		padLen := 200 - len(phrase) - 2 - len(urlBase) - len(head) - len(delim) - tailPrefixLen
		if padLen < 0 {
			padLen = 0
		}
		rawMsg := phrase + ": " + strings.Repeat("p", padLen) + urlBase + key
		jsonBody := fmt.Sprintf(`{"error":{"message":%q}}`, rawMsg)

		// 1. parseSTTResponse must classify from unredacted text while storing only redacted text.
		_, sttErr := parseSTTResponse([]byte(jsonBody), status, 0, 1.0, key)
		if sttErr == nil {
			rt.Fatal("parseSTTResponse: expected error")
		}
		if kindOf(sttErr) != failForbidden {
			rt.Fatalf("parseSTTResponse misclassified %q (status=%d): got %q, want %q", phrase, status, kindOf(sttErr), failForbidden)
		}
		var sttFail *failure
		if !errors.As(sttErr, &sttFail) {
			rt.Fatalf("parseSTTResponse: missing *failure")
		}
		for _, out := range []string{sttFail.msg, sttErr.Error()} {
			if strings.Contains(out, key) || strings.Contains(out, head) || strings.Contains(out, tailPrefix) {
				rt.Fatalf("parseSTTResponse leaked secret: key=%q out=%q", key, out)
			}
			if redactSecrets(out, key) != out {
				rt.Fatalf("parseSTTResponse output not idempotent: %q", out)
			}
		}
		sttEnvelopeCases++

		// 2. checkTTSContentType must classify from unredacted text while storing only redacted text.
		contentType := rapid.SampledFrom([]string{"application/json", "text/plain"}).Draw(rt, "content_type")
		ttsBody := jsonBody
		if contentType == "text/plain" {
			ttsBody = rawMsg
		}
		resp := &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{contentType}},
			Body:       io.NopCloser(strings.NewReader(ttsBody)),
		}
		ttsErr := checkTTSContentType(resp, key)
		if ttsErr == nil {
			rt.Fatal("checkTTSContentType: expected error")
		}
		if kindOf(ttsErr) != failForbidden {
			rt.Fatalf("checkTTSContentType misclassified %q (status=%d, ct=%s): got %q, want %q",
				phrase, status, contentType, kindOf(ttsErr), failForbidden)
		}
		var ttsFail *failure
		if !errors.As(ttsErr, &ttsFail) {
			rt.Fatalf("checkTTSContentType: missing *failure")
		}
		for _, out := range []string{ttsFail.msg, ttsErr.Error()} {
			if strings.Contains(out, key) || strings.Contains(out, head) || strings.Contains(out, tailPrefix) {
				rt.Fatalf("checkTTSContentType leaked secret: key=%q out=%q", key, out)
			}
			if redactSecrets(out, key) != out {
				rt.Fatalf("checkTTSContentType output not idempotent: %q", out)
			}
		}
		ttsContentCases++
	})
	minChecks := 100
	if testing.Short() {
		minChecks = 20
	}
	if sttEnvelopeCases < minChecks || ttsContentCases < minChecks {
		t.Fatalf("anti-vacuity: stt=%d tts=%d", sttEnvelopeCases, ttsContentCases)
	}
}
