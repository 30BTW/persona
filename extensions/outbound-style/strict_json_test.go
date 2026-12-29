package main

import (
	"bufio"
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
