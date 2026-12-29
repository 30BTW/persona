package outboundstyle

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type rawRPCFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ext.Error      `json:"error,omitempty"`
}

// startRawRPCServer runs ext.Serve over in-memory pipes so tests can send
// intentionally malformed or non-schema JSON frames end-to-end without the
// exttest client-side schema checker aborting the test on negative cases.
func startRawRPCServer(t *testing.T, prog ext.Program, modelCalls *atomic.Int32) func(method string, paramsRaw []byte) rawRPCFrame {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- ext.Serve(ctx, inR, outW, prog)
		_ = outW.Close()
	}()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		_ = outR.Close()
		<-done
	})

	var (
		writeMu sync.Mutex
		nextID  atomic.Int64
		pendMu  sync.Mutex
		pending = make(map[string]chan rawRPCFrame)
	)
	writeRaw := func(line []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err := inW.Write(append(line, '\n'))
		return err
	}

	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
		for sc.Scan() {
			var f rawRPCFrame
			if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
				continue
			}
			if f.Method == "model.complete" && f.ID != "" {
				if modelCalls != nil {
					modelCalls.Add(1)
				}
				resBytes, _ := json.Marshal(wire.ModelCompleteResult{
					Text:       "Please confirm the rollout window before Friday.",
					Model:      "fixture-model",
					StopReason: "end_turn",
					Usage:      wire.ModelUsage{Requests: 1},
				})
				reply, _ := json.Marshal(rawRPCFrame{ID: f.ID, Result: resBytes})
				_ = writeRaw(reply)
				continue
			}
			if f.ID != "" {
				pendMu.Lock()
				ch := pending[f.ID]
				delete(pending, f.ID)
				pendMu.Unlock()
				if ch != nil {
					ch <- f
				}
			}
		}
	}()

	call := func(method string, paramsRaw []byte) rawRPCFrame {
		t.Helper()
		id := fmt.Sprintf("r%d", nextID.Add(1))
		ch := make(chan rawRPCFrame, 1)
		pendMu.Lock()
		pending[id] = ch
		pendMu.Unlock()
		line := fmt.Sprintf(`{"id":%q,"method":%q,"params":%s}`, id, method, string(paramsRaw))
		if err := writeRaw([]byte(line)); err != nil {
			t.Fatalf("write %s: %v", method, err)
		}
		return <-ch
	}

	initParams, _ := json.Marshal(wire.InitializeParams{
		Protocol: ext.Protocol,
		Hub:      wire.HubInfo{Capabilities: []string{wire.HubCapabilityExtensionDrain}},
	})
	initResp := call(wire.MethodInitialize, initParams)
	if initResp.Error != nil {
		t.Fatalf("initialize failed: %+v", initResp.Error)
	}
	return call
}

func TestStrictJSONBoundaryRejectsSmugglingAndMalformedPayloads(t *testing.T) {
	prog := Program()
	var modelCalls atomic.Int32
	call := startRawRPCServer(t, prog, &modelCalls)

	rejectPrepare := []struct {
		name string
		raw  []byte
	}{
		{
			name: "case-folded duplicate privacy_scope escalation",
			raw:  []byte(`{"surface":"message","purpose":"inform","privacy_scope":"owner_private","PRIVACY_SCOPE":"external_shared","text":"OWNER SECRET DRAFT"}`),
		},
		{
			name: "case-folded duplicate text",
			raw:  []byte(`{"surface":"message","purpose":"inform","text":"safe","TEXT":"injected"}`),
		},
		{
			name: "exact duplicate purpose",
			raw:  []byte(`{"surface":"message","purpose":"inform","purpose":"ask","text":"hello"}`),
		},
		{
			name: "non-canonical uppercase privacy_scope smuggling",
			raw:  []byte(`{"surface":"message","purpose":"inform","PRIVACY_SCOPE":"external_shared","text":"OWNER SECRET DRAFT"}`),
		},
		{
			name: "unicode kelvin fold duplicate ask",
			raw:  []byte("{\"surface\":\"message\",\"purpose\":\"inform\",\"ask\":\"a\",\"as\u212a\":\"b\",\"text\":\"hello\"}"),
		},
		{
			name: "nested slot case-folded duplicate id",
			raw:  []byte(`{"surface":"message","purpose":"inform","text":"hi ⟦r1⟧","slots":[{"id":"r1","ID":"r2","kind":"mention"}]}`),
		},
		{
			name: "nested annotation case-folded duplicate code",
			raw:  []byte(`{"surface":"message","purpose":"inform","text":"hello","annotations_in":[{"code":"a","CODE":"b","severity":"soft","message":"m"}]}`),
		},
		{
			name: "unpaired high surrogate in text",
			raw:  []byte(`{"surface":"message","purpose":"inform","text":"hello \uD800 world"}`),
		},
		{
			name: "unpaired low surrogate in slot id",
			raw:  []byte(`{"surface":"message","purpose":"inform","text":"hello","slots":[{"id":"r\uDC00","kind":"mention"}]}`),
		},
		{
			name: "reversed surrogate pair",
			raw:  []byte(`{"surface":"message","purpose":"inform","text":"\uDC00\uD800"}`),
		},
		{
			name: "null prepare params",
			raw:  []byte(`null`),
		},
		{
			name: "array prepare params",
			raw:  []byte(`[]`),
		},
		{
			name: "oversized prepare payload",
			raw:  []byte(`{"surface":"message","purpose":"inform","text":"` + strings.Repeat("a", maxPrepareParamsBytes+64) + `"}`),
		},
		{
			name: "excessive nesting depth",
			raw:  []byte(`{"surface":"message","purpose":"inform","text":"hi","extra":` + strings.Repeat("[", maxJSONDepth+5) + strings.Repeat("]", maxJSONDepth+5) + `}`),
		},
	}

	for _, tc := range rejectPrepare {
		t.Run("prepare_reject/"+tc.name, func(t *testing.T) {
			resp := call("outbound.prepare", tc.raw)
			if resp.Error == nil || resp.Error.Code != "invalid_params" {
				t.Fatalf("prepare %s: got resp=%+v, want invalid_params error", tc.name, resp)
			}
			if strings.Contains(resp.Error.Message, "OWNER SECRET") {
				t.Fatalf("error message leaked body: %q", resp.Error.Message)
			}
		})
	}
	if modelCalls.Load() != 0 {
		t.Fatalf("rejected prepare payloads must never invoke model.complete, got %d calls", modelCalls.Load())
	}

	// Direct namespace handler checks for raw invalid UTF-8 bytes and trailing JSON
	// tokens (which cannot be framed inside a single valid JSON-RPC envelope).
	outboundHandler := prog.Namespaces[ext.OutboundNamespace]
	t.Run("prepare_reject/raw_invalid_utf8", func(t *testing.T) {
		badUTF8 := json.RawMessage([]byte("{\"surface\":\"message\",\"purpose\":\"inform\",\"text\":\"hi\xff\"}"))
		_, err := outboundHandler(context.Background(), "prepare", badUTF8)
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != "invalid_params" {
			t.Fatalf("raw invalid UTF-8 prepare: got %v, want invalid_params", err)
		}
	})
	t.Run("prepare_reject/trailing_json_token", func(t *testing.T) {
		trailing := json.RawMessage(`{"surface":"message","purpose":"inform","text":"hello"}{"extra":1}`)
		_, err := outboundHandler(context.Background(), "prepare", trailing)
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != "invalid_params" {
			t.Fatalf("trailing token prepare: got %v, want invalid_params", err)
		}
	})

	rejectObserve := []struct {
		name string
		raw  []byte
	}{
		{
			name: "case-folded duplicate channel",
			raw:  []byte(`{"surface":"message","kind":"sent","channel":"im","CHANNEL":"email"}`),
		},
		{
			name: "non-canonical uppercase kind",
			raw:  []byte(`{"surface":"message","KIND":"sent","channel":"im"}`),
		},
		{
			name: "unpaired surrogate in channel",
			raw:  []byte(`{"surface":"message","kind":"sent","channel":"im\uD800"}`),
		},
		{
			name: "null observe params",
			raw:  []byte(`null`),
		},
		{
			name: "oversized observe payload",
			raw:  []byte(`{"surface":"message","kind":"sent","doc_ref":"` + strings.Repeat("a", maxObserveParamsBytes+64) + `"}`),
		},
	}
	for _, tc := range rejectObserve {
		t.Run("observe_reject/"+tc.name, func(t *testing.T) {
			resp := call("outbound.observe", tc.raw)
			if resp.Error == nil || resp.Error.Code != "invalid_params" {
				t.Fatalf("observe %s: got resp=%+v, want invalid_params error", tc.name, resp)
			}
		})
	}

	// Safe controls: valid surrogate pairs, escaped backslashes before uD800,
	// contribution field, and additive unknown fields (A6 rolling-upgrade) must pass.
	t.Run("prepare_accept/valid_surrogate_pair_and_escaped_backslash_and_additive_field", func(t *testing.T) {
		raw := []byte(`{"contribution":"outbound-style","surface":"message","purpose":"inform","privacy_scope":"internal_workspace","text":"Hello   \uD83D\uDE00 \\uD800","future_additive_flag":true,"future_map":{"A":1,"a":2}}`)
		resp := call("outbound.prepare", raw)
		if resp.Error != nil {
			t.Fatalf("valid prepare control failed: %+v", resp.Error)
		}
		var out wire.OutboundPrepareResult
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			t.Fatalf("unmarshal result: %v", err)
		}
		if out.Text != "Hello 😀 \\uD800" {
			t.Fatalf("text = %q, want %q", out.Text, "Hello 😀 \\uD800")
		}
	})
	t.Run("prepare_accept/schema_valid_escaped_surrogate_pair_payload_over_2MiB", func(t *testing.T) {
		// Wire schema allows up to 100,000 runes each for text and ask; each
		// non-BMP rune encoded as a JSON UTF-16 surrogate pair takes 12 bytes
		// (~2.4 MB combined), which must not be rejected before decoding.
		const (
			textEmojiCount = 99998
			askEmojiCount  = 100000
		)
		escapedEmoji := `\uD83D\uDE00`
		raw := []byte(`{"contribution":"outbound-style","surface":"message","purpose":"inform","privacy_scope":"internal_workspace","text":"  ` +
			strings.Repeat(escapedEmoji, textEmojiCount) +
			`","ask":"` +
			strings.Repeat(escapedEmoji, askEmojiCount) +
			`"}`)
		if len(raw) <= 2<<20 {
			t.Fatalf("test setup error: payload len=%d must exceed 2 MiB", len(raw))
		}
		resp := call("outbound.prepare", raw)
		if resp.Error != nil {
			t.Fatalf("schema-valid escaped prepare payload (%d bytes) rejected: %+v", len(raw), resp.Error)
		}
		var out wire.OutboundPrepareResult
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			t.Fatalf("unmarshal result: %v", err)
		}
		if utf8.RuneCountInString(out.Text) != textEmojiCount || !strings.HasPrefix(out.Text, "😀") {
			t.Fatalf("normalized text runes=%d, want %d leading emoji", utf8.RuneCountInString(out.Text), textEmojiCount)
		}
	})
	t.Run("observe_accept/valid_with_additive_field", func(t *testing.T) {
		raw := []byte(`{"contribution":"outbound-style","surface":"message","kind":"sent","channel":"im","future_meta":{"Key":1,"key":2}}`)
		resp := call("outbound.observe", raw)
		if resp.Error != nil {
			t.Fatalf("valid observe control failed: %+v", resp.Error)
		}
	})
}

func TestCanonicalFoldMatchesUnicodeSimpleFold(t *testing.T) {
	// Verify every rune with a non-trivial Unicode SimpleFold orbit maps to the
	// exact same canonicalFoldRune across all members of its orbit, matching
	// Go encoding/json strings.EqualFold.
	orbitsChecked := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		next := unicode.SimpleFold(r)
		if next == r {
			continue
		}
		orbitsChecked++
		base := canonicalFoldRune(r)
		if canonicalFoldRune(next) != base {
			t.Fatalf("fold mismatch between %U and %U: %U vs %U", r, next, base, canonicalFoldRune(next))
		}
		if !strings.EqualFold(string(r), string(next)) {
			t.Fatalf("SimpleFold pair %U/%U failed strings.EqualFold", r, next)
		}
	}
	if orbitsChecked < 2000 {
		t.Fatalf("anti-vacuity failure: orbitsChecked=%d", orbitsChecked)
	}
}

func TestStrictJSONConcurrentAndSeededProperty(t *testing.T) {
	prog := Program()
	outboundHandler := prog.Namespaces[ext.OutboundNamespace]

	invalidInputs := []json.RawMessage{
		json.RawMessage(`{"surface":"message","purpose":"inform","privacy_scope":"owner_private","PRIVACY_SCOPE":"external_shared","text":"x"}`),
		json.RawMessage(`{"surface":"message","purpose":"inform","text":"bad \uD800"}`),
		json.RawMessage([]byte("{\"surface\":\"message\",\"purpose\":\"inform\",\"text\":\"bad\xfe\"}")),
		json.RawMessage(`{"surface":"message","purpose":"inform","slots":[{"id":"a","ID":"b","kind":"mention"}],"text":"hi"}`),
		json.RawMessage(`null`),
		json.RawMessage(`{"surface":"message","purpose":"inform","PRIVACY_SCOPE":"external_shared","text":"x"}`),
	}
	validInputs := []json.RawMessage{
		json.RawMessage(`{"surface":"message","purpose":"inform","privacy_scope":"internal_workspace","text":"Hello   world"}`),
		json.RawMessage(`{"surface":"message","purpose":"ask","privacy_scope":"internal_workspace","text":"Hi   \uD83D\uDE80","future_field":{"X":1,"x":2}}`),
		json.RawMessage(`{"contribution":"outbound-style","surface":"message","purpose":"review","privacy_scope":"internal_workspace","text":"Check   \\uD800"}`),
	}

	var (
		wg            sync.WaitGroup
		rejectedCount atomic.Int64
		acceptedCount atomic.Int64
	)
	for seed := uint64(1); seed <= 8; seed++ {
		wg.Add(1)
		go func(s uint64) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(s, s*4099+7))
			for step := 0; step < 40; step++ {
				if rng.IntN(2) == 0 {
					raw := invalidInputs[rng.IntN(len(invalidInputs))]
					_, err := outboundHandler(context.Background(), "prepare", raw)
					var coded *ext.Error
					if !errors.As(err, &coded) || coded.Code != "invalid_params" {
						t.Errorf("seed=%d step=%d: invalid payload passed: err=%v", s, step, err)
						continue
					}
					rejectedCount.Add(1)
				} else {
					raw := validInputs[rng.IntN(len(validInputs))]
					res, err := outboundHandler(context.Background(), "prepare", raw)
					if err != nil {
						t.Errorf("seed=%d step=%d: valid payload rejected: %v", s, step, err)
						continue
					}
					out, ok := res.(wire.OutboundPrepareResult)
					if !ok || out.Text == "" {
						t.Errorf("seed=%d step=%d: unexpected result %#v", s, step, res)
						continue
					}
					acceptedCount.Add(1)
				}
			}
		}(seed)
	}
	wg.Wait()
	if rejectedCount.Load() == 0 || acceptedCount.Load() == 0 {
		t.Fatalf("anti-vacuity failure: rejected=%d accepted=%d", rejectedCount.Load(), acceptedCount.Load())
	}
}

// TestStrictJSONSeededPropertyInvariants exercises strict JSON validation across
// 16 deterministic seeds with synthesized valid/invalid payloads covering
// Unicode SimpleFold duplicate keys, non-canonical schema key casing, paired
// and unpaired UTF-16 surrogates, raw invalid UTF-8, depth limits, trailing
// tokens, additive rolling-upgrade fields, and exact 4 MiB / 64 KiB byte bounds.
// Zero third-party dependencies, zero time.Sleep, and zero -short skipping.
func TestStrictJSONSeededPropertyInvariants(t *testing.T) {
	const (
		seedCount    = 16
		stepsPerSeed = 32
	)
	prepareKeys := []string{
		"contribution", "surface", "purpose", "channel", "origin",
		"audience", "privacy_scope", "text", "ask", "lang",
		"recipient_count", "is_group", "slots", "annotations_in",
	}
	observeKeys := []string{
		"contribution", "surface", "kind", "channel",
		"account_hash", "doc_ref", "timestamp",
	}
	mutateFoldKey := func(rng *rand.Rand, key string) string {
		// Replace a rune that has a distinct SimpleFold partner (ASCII letter,
		// 'k' -> Kelvin U+212A, or 's' -> long-s U+017F).
		if rng.IntN(3) == 0 && strings.ContainsRune(key, 'k') {
			return strings.Replace(key, "k", "\u212A", 1)
		}
		if rng.IntN(3) == 0 && strings.ContainsRune(key, 's') {
			return strings.Replace(key, "s", "\u017F", 1)
		}
		b := []byte(key)
		for i, c := range b {
			if c >= 'a' && c <= 'z' {
				b[i] = c - ('a' - 'A')
				return string(b)
			}
		}
		return strings.ToUpper(key)
	}

	var (
		validAccepted        int
		validSurrogatePair   int
		validAdditiveNested  int
		unpairedSurrogateRej int
		invalidUTF8Rej       int
		dupExactRej          int
		dupFoldRej           int
		nonCanonicalCaseRej  int
		nestedSlotFoldDupRej int
		depthOverRej         int
		trailingTokenRej     int
		observeSizeExactOK   int
		observeSizeOverRej   int
		prepareSizeExact4MiB int
		prepareSizeOver4MiB  int
	)

	for seed := uint64(1); seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*2654435761+97))

		// Exact 64 KiB observe byte boundary per seed.
		prefix := `{"surface":"message","kind":"sent","doc_ref":"`
		suffix := `"}`
		fillLen := maxObserveParamsBytes - len(prefix) - len(suffix)
		exactObs := []byte(prefix + strings.Repeat("a", fillLen) + suffix)
		if len(exactObs) != maxObserveParamsBytes {
			t.Fatalf("seed=%d: exactObs len=%d want %d", seed, len(exactObs), maxObserveParamsBytes)
		}
		if err := validateStrictOutboundJSON(exactObs, maxObserveParamsBytes, observeParamsSchema); err != nil {
			t.Fatalf("seed=%d: exact 64 KiB observe payload rejected: %v", seed, err)
		}
		observeSizeExactOK++

		overObs := []byte(prefix + strings.Repeat("a", fillLen+1) + suffix)
		if err := validateStrictOutboundJSON(overObs, maxObserveParamsBytes, observeParamsSchema); err == nil {
			t.Fatalf("seed=%d: 64 KiB+1 observe payload accepted", seed)
		}
		observeSizeOverRej++

		for step := 0; step < stepsPerSeed; step++ {
			switch rng.IntN(10) {
			case 0: // Valid prepare object with paired UTF-16 surrogate escapes and escaped backslash.
				hi := 0xD800 + rng.IntN(0x400)
				lo := 0xDC00 + rng.IntN(0x400)
				raw := fmt.Appendf(nil,
					`{"surface":"message","purpose":"inform","text":"ok \u%04X\u%04X \\uD800","slots":[{"id":"s%d","kind":"mention","label":"L"}]}`,
					hi, lo, step)
				if err := validateStrictOutboundJSON(raw, maxPrepareParamsBytes, prepareParamsSchema); err != nil {
					t.Fatalf("seed=%d step=%d: valid surrogate pair payload rejected: %v", seed, step, err)
				}
				validAccepted++
				validSurrogatePair++

			case 1: // Valid additive unknown nested object with distinct-case keys (allowed), while exact dup still rejected.
				raw := fmt.Appendf(nil,
					`{"surface":"message","purpose":"inform","text":"hi","future_%d":{"Tag":1,"tag":2}}`, step)
				if err := validateStrictOutboundJSON(raw, maxPrepareParamsBytes, prepareParamsSchema); err != nil {
					t.Fatalf("seed=%d step=%d: valid additive payload rejected: %v", seed, step, err)
				}
				validAdditiveNested++

				dupAdditive := fmt.Appendf(nil,
					`{"surface":"message","purpose":"inform","text":"hi","future_%d":{"tag":1,"tag":2}}`, step)
				if err := validateStrictOutboundJSON(dupAdditive, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
					t.Fatalf("seed=%d step=%d: exact duplicate inside additive object accepted", seed, step)
				}
				dupExactRej++

			case 2: // Unpaired UTF-16 surrogates (high-only, low-only, reversed, high+BMP).
				hi := 0xD800 + rng.IntN(0x400)
				lo := 0xDC00 + rng.IntN(0x400)
				var payload string
				switch rng.IntN(4) {
				case 0:
					payload = fmt.Sprintf(`{"surface":"message","purpose":"inform","text":"x \u%04X y"}`, hi)
				case 1:
					payload = fmt.Sprintf(`{"surface":"message","purpose":"inform","text":"x \u%04X y"}`, lo)
				case 2:
					payload = fmt.Sprintf(`{"surface":"message","purpose":"inform","text":"\u%04X\u%04X"}`, lo, hi)
				default:
					payload = fmt.Sprintf(`{"surface":"message","purpose":"inform","text":"\u%04X\u0041"}`, hi)
				}
				if err := validateStrictOutboundJSON([]byte(payload), maxPrepareParamsBytes, prepareParamsSchema); err == nil {
					t.Fatalf("seed=%d step=%d: unpaired surrogate accepted: %s", seed, step, payload)
				}
				unpairedSurrogateRej++

			case 3: // Raw invalid UTF-8 bytes in JSON string.
				badByte := byte(0x80 + rng.IntN(0x80))
				raw := append([]byte(`{"surface":"message","purpose":"inform","text":"a`), badByte)
				raw = append(raw, []byte(`b"}`)...)
				if err := validateStrictOutboundJSON(raw, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
					t.Fatalf("seed=%d step=%d: invalid UTF-8 byte 0x%02x accepted", seed, step, badByte)
				}
				invalidUTF8Rej++

			case 4: // Folded duplicate key on prepare or observe schema.
				if rng.IntN(2) == 0 {
					k := prepareKeys[rng.IntN(len(prepareKeys))]
					alt := mutateFoldKey(rng, k)
					raw := fmt.Appendf(nil, `{%q:"a",%q:"b"}`, k, alt)
					if err := validateStrictOutboundJSON(raw, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
						t.Fatalf("seed=%d step=%d: folded duplicate prepare key (%q,%q) accepted", seed, step, k, alt)
					}
				} else {
					k := observeKeys[rng.IntN(len(observeKeys))]
					alt := mutateFoldKey(rng, k)
					raw := fmt.Appendf(nil, `{%q:"a",%q:"b"}`, k, alt)
					if err := validateStrictOutboundJSON(raw, maxObserveParamsBytes, observeParamsSchema); err == nil {
						t.Fatalf("seed=%d step=%d: folded duplicate observe key (%q,%q) accepted", seed, step, k, alt)
					}
				}
				dupFoldRej++

			case 5: // Single non-canonical casing for a known schema key.
				k := prepareKeys[rng.IntN(len(prepareKeys))]
				alt := mutateFoldKey(rng, k)
				raw := fmt.Appendf(nil, `{%q:"val"}`, alt)
				if err := validateStrictOutboundJSON(raw, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
					t.Fatalf("seed=%d step=%d: non-canonical key %q (canonical %q) accepted", seed, step, alt, k)
				}
				nonCanonicalCaseRej++

			case 6: // Nested struct array element folded duplicate (slots / annotations_in).
				var raw []byte
				if rng.IntN(2) == 0 {
					raw = []byte(`{"surface":"message","purpose":"inform","text":"hi","slots":[{"id":"1","ID":"2"}]}`)
				} else {
					raw = []byte(`{"surface":"message","purpose":"inform","text":"hi","annotations_in":[{"code":"c1","CODE":"c2"}]}`)
				}
				if err := validateStrictOutboundJSON(raw, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
					t.Fatalf("seed=%d step=%d: nested array element folded duplicate accepted", seed, step)
				}
				nestedSlotFoldDupRej++

			case 7: // Nesting depth limit boundary: depth == maxJSONDepth ok, depth == maxJSONDepth+1 rejected.
				// Top-level object is depth 1, array/object under "extra" adds depth.
				okArrays := maxJSONDepth - 1
				okRaw := []byte(`{"extra":` + strings.Repeat("[", okArrays) + strings.Repeat("]", okArrays) + `}`)
				if err := validateStrictOutboundJSON(okRaw, maxPrepareParamsBytes, prepareParamsSchema); err != nil {
					t.Fatalf("seed=%d step=%d: valid depth %d rejected: %v", seed, step, maxJSONDepth, err)
				}
				badRaw := []byte(`{"extra":` + strings.Repeat("[", okArrays+1) + strings.Repeat("]", okArrays+1) + `}`)
				if err := validateStrictOutboundJSON(badRaw, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
					t.Fatalf("seed=%d step=%d: depth %d accepted past limit", seed, step, maxJSONDepth+1)
				}
				depthOverRej++

			case 8: // Trailing JSON tokens after valid object.
				tails := []string{`{}`, `[]`, `null`, `true`, `123`, `"x"`}
				tail := tails[rng.IntN(len(tails))]
				raw := []byte(`{"surface":"message","purpose":"inform","text":"ok"} ` + tail)
				if err := validateStrictOutboundJSON(raw, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
					t.Fatalf("seed=%d step=%d: trailing token %s accepted", seed, step, tail)
				}
				trailingTokenRej++

			case 9: // Exact duplicate canonical key.
				k := prepareKeys[rng.IntN(len(prepareKeys))]
				raw := fmt.Appendf(nil, `{%q:"a",%q:"b"}`, k, k)
				if err := validateStrictOutboundJSON(raw, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
					t.Fatalf("seed=%d step=%d: exact duplicate key %q accepted", seed, step, k)
				}
				dupExactRej++
			}
		}
	}

	// Exact 4 MiB escaped surrogate-pair boundary check for prepare:
	// len == maxPrepareParamsBytes accepted; len == maxPrepareParamsBytes+1 rejected.
	prepPrefix := `{"surface":"message","purpose":"inform","text":"`
	prepSuffix := `"}`
	escapedPair := `\uD83D\uDE00` // 12 bytes per surrogate pair
	avail := maxPrepareParamsBytes - len(prepPrefix) - len(prepSuffix)
	pairCount := avail / len(escapedPair)
	padLen := avail - pairCount*len(escapedPair)
	var exactPrep bytes.Buffer
	exactPrep.Grow(maxPrepareParamsBytes + 1)
	exactPrep.WriteString(prepPrefix)
	for i := 0; i < pairCount; i++ {
		exactPrep.WriteString(escapedPair)
	}
	for i := 0; i < padLen; i++ {
		exactPrep.WriteByte('a')
	}
	exactPrep.WriteString(prepSuffix)
	if exactPrep.Len() != maxPrepareParamsBytes {
		t.Fatalf("exactPrep len=%d want %d", exactPrep.Len(), maxPrepareParamsBytes)
	}
	if err := validateStrictOutboundJSON(exactPrep.Bytes(), maxPrepareParamsBytes, prepareParamsSchema); err != nil {
		t.Fatalf("exact 4 MiB escaped prepare payload rejected: %v", err)
	}
	prepareSizeExact4MiB++

	overPrep := make([]byte, maxPrepareParamsBytes+1)
	copy(overPrep, prepPrefix)
	copy(overPrep[len(prepPrefix):], exactPrep.Bytes()[len(prepPrefix):maxPrepareParamsBytes-len(prepSuffix)])
	overPrep[maxPrepareParamsBytes-len(prepSuffix)] = 'a'
	copy(overPrep[maxPrepareParamsBytes-len(prepSuffix)+1:], prepSuffix)
	if err := validateStrictOutboundJSON(overPrep, maxPrepareParamsBytes, prepareParamsSchema); err == nil {
		t.Fatalf("4 MiB+1 prepare payload accepted")
	}
	prepareSizeOver4MiB++

	if validAccepted == 0 || validSurrogatePair == 0 || validAdditiveNested == 0 ||
		unpairedSurrogateRej == 0 || invalidUTF8Rej == 0 || dupExactRej == 0 ||
		dupFoldRej == 0 || nonCanonicalCaseRej == 0 || nestedSlotFoldDupRej == 0 ||
		depthOverRej == 0 || trailingTokenRej == 0 || observeSizeExactOK == 0 ||
		observeSizeOverRej == 0 || prepareSizeExact4MiB == 0 || prepareSizeOver4MiB == 0 {
		t.Fatalf("anti-vacuity failure: valid=%d pair=%d add=%d unp=%d utf8=%d dupE=%d dupF=%d nonCanon=%d slotDup=%d depth=%d trail=%d obsOK=%d obsOver=%d prepOK=%d prepOver=%d",
			validAccepted, validSurrogatePair, validAdditiveNested,
			unpairedSurrogateRej, invalidUTF8Rej, dupExactRej,
			dupFoldRej, nonCanonicalCaseRej, nestedSlotFoldDupRej,
			depthOverRej, trailingTokenRej, observeSizeExactOK,
			observeSizeOverRej, prepareSizeExact4MiB, prepareSizeOver4MiB)
	}
}
