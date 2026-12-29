package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestStrictJSONRejectsDuplicateCaseFoldedTrailingAndInvalidUTF8(t *testing.T) {
	t.Run("decode_unit", func(t *testing.T) {
		badCases := []struct {
			name string
			raw  []byte
		}{
			{"duplicate_top_key", []byte(`{"space":"a","space":"b"}`)},
			{"case_folded_key", []byte(`{"SPACE":"a"}`)},
			{"trailing_token", []byte(`{"space":"a"}{"space":"b"}`)},
			{"invalid_utf8", []byte("{\"space\":\"\xff\"}")},
			{"deep_nesting", []byte(strings.Repeat(`{"a":`, 80) + `1` + strings.Repeat(`}`, 80))},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				var a schemaArgs
				if err := decode(json.RawMessage(tc.raw), &a); err == nil {
					t.Fatalf("decode(%s) unexpectedly succeeded: %+v", tc.name, a)
				}
			})
		}
	})

	t.Run("entity_write_and_type_write_desyncs_blocked", func(t *testing.T) {
		s := start(t, store.Open(""))
		defer s.finish()

		spID := asStr(t, get(t, s.done("space_write", `{"name":"Alpha","template":"project","samples":false}`), "id"))
		eID := asStr(t, get(t, s.done("entity_write", fmt.Sprintf(
			`{"space":%q,"type":"task","title":"Original","values":{"effort":2}}`, spID)), "id"))

		// Case-folded ID alongside entities must not bypass the single-vs-batch conflict check.
		if msg := s.failed("entity_write", fmt.Sprintf(
			`{"space":%q,"entities":[{"type":"task","title":"Batch"}],"ID":%q}`, spID, eID)); msg == "" {
			t.Fatal("case-folded ID bypassed batch/single mutual exclusion")
		}
		// Case-folded ENTITIES alongside single fields must not silently ignore the batch.
		if msg := s.failed("entity_write", fmt.Sprintf(
			`{"space":%q,"ENTITIES":[{"type":"task","title":"Batch"}],"type":"task","title":"Single"}`, spID)); msg == "" {
			t.Fatal("case-folded ENTITIES bypassed batch check")
		}
		// Duplicate key inside nested values map must not silently override the first value.
		if msg := s.failed("entity_write", fmt.Sprintf(
			`{"id":%q,"values":{"effort":2,"effort":99}}`, eID)); msg == "" {
			t.Fatal("duplicate key inside values map was accepted")
		}
		// Case-folded field inside type_write merge must not silently drop the edit while succeeding.
		if msg := s.failed("type_write", fmt.Sprintf(
			`{"space":%q,"type":{"key":"task","NAME":"RenamedTask"},"merge":true}`, spID)); msg == "" {
			t.Fatal("case-folded NAME in type_write merge was accepted")
		}

		// Verify store state is completely unchanged.
		got := s.done("query", fmt.Sprintf(`{"space":%q,"type":"task"}`, spID))
		if total := get(t, got, "total"); total != float64(1) {
			t.Fatalf("unexpected task count after rejected writes: %v", got)
		}
		if effort := get(t, got, "entities", 0, "values", "effort"); effort != float64(2) {
			t.Fatalf("effort mutated after rejected write: %v", effort)
		}
	})

	t.Run("delete_and_rpc_envelope_reject_duplicate_and_case_folded_keys", func(t *testing.T) {
		s := start(t, store.Open(""))
		defer s.finish()

		s1 := asStr(t, get(t, s.done("space_write", `{"name":"Keep1"}`), "id"))
		s2 := asStr(t, get(t, s.done("space_write", `{"name":"Keep2"}`), "id"))

		// Tool-level duplicate and case-folded keys on delete must fail closed.
		for _, args := range []string{
			fmt.Sprintf(`{"space":%q,"space":%q}`, s1, s2),
			fmt.Sprintf(`{"space":%q,"SPACE":%q}`, s1, s2),
			fmt.Sprintf(`{"SPACE":%q}`, s1),
		} {
			if msg := s.failed("delete", args); msg == "" {
				t.Fatalf("delete(%s) unexpectedly succeeded", args)
			}
		}

		// JSON-RPC tools/call params with duplicate or case-folded name/arguments must fail with -32602.
		for _, params := range []string{
			fmt.Sprintf(`{"name":"schema","name":"delete","arguments":{"space":%q}}`, s1),
			fmt.Sprintf(`{"NAME":"delete","arguments":{"space":%q}}`, s1),
			fmt.Sprintf(`{"name":"delete","ARGUMENTS":{"space":%q}}`, s1),
			fmt.Sprintf(`{"name":"schema","arguments":{},"arguments":{"space":%q}}`, s1),
		} {
			resp := s.rpc("tools/call", params)
			if code := get(t, resp, "error", "code"); code != float64(codeInvalidParams) {
				t.Fatalf("tools/call(%s) error code = %v, want %d (resp=%v)", params, code, codeInvalidParams, resp)
			}
		}

		// JSON-RPC envelope with duplicate or case-folded method/params must fail with -32600.
		for _, line := range []string{
			fmt.Sprintf(`{"jsonrpc":"2.0","id":101,"method":"ping","method":"tools/call","params":{"name":"delete","arguments":{"space":%q}}}`, s1),
			fmt.Sprintf(`{"jsonrpc":"2.0","id":102,"METHOD":"tools/call","params":{"name":"delete","arguments":{"space":%q}}}`, s1),
			fmt.Sprintf(`{"JSONRPC":"2.0","id":103,"method":"tools/call","params":{"name":"delete","arguments":{"space":%q}}}`, s1),
		} {
			resp := s.call(line)
			if code := get(t, resp, "error", "code"); code != float64(codeInvalidRequest) {
				t.Fatalf("envelope(%s) error code = %v, want %d (resp=%v)", line, code, codeInvalidRequest, resp)
			}
		}

		// Duplicate id in envelope must fail with -32600 and id null rather than picking one id.
		dupIDResp := s.call(`{"jsonrpc":"2.0","id":1,"id":2,"method":"ping"}`)
		if code := get(t, dupIDResp, "error", "code"); code != float64(codeInvalidRequest) || dupIDResp["id"] != nil {
			t.Fatalf("duplicate id resp = %v, want -32600 with id null", dupIDResp)
		}

		// Truncated or concatenated JSON lines must remain -32700 Parse error.
		for _, line := range []string{
			`{"jsonrpc":"2.0","id":1,"method":"ping"`,
			`{"jsonrpc":"2.0","id":1,"method":"ping"}{"extra":1}`,
		} {
			resp := s.call(line)
			if code := get(t, resp, "error", "code"); code != float64(codeParse) {
				t.Fatalf("malformed line(%s) error code = %v, want %d (resp=%v)", line, code, codeParse, resp)
			}
		}

		// Both spaces must still exist.
		overview := s.done("schema", `{}`)
		if spaces := asList(t, get(t, overview, "spaces")); len(spaces) != 2 {
			t.Fatalf("spaces after refused calls = %d, want 2", len(spaces))
		}
	})

	t.Run("travel_write_tools_reject_duplicate_and_case_folded_keys", func(t *testing.T) {
		s, tripID := travelSession(t, t.TempDir())
		rep := s.done("trip_report", rawArgs(t, map[string]any{"trip_id": tripID}))
		rev := asStr(t, get(t, rep, "revision"))

		if msg := s.failed("trip_setup", fmt.Sprintf(
			`{"trip_id":%q,"revision":%q,"enabled":true,"ENABLED":false}`, tripID, rev)); msg == "" {
			t.Fatal("trip_setup accepted case-folded ENABLED")
		}
		if msg := s.failed("trip_setup", fmt.Sprintf(
			`{"trip_id":%q,"revision":%q,"enabled":true,"enabled":false}`, tripID, rev)); msg == "" {
			t.Fatal("trip_setup accepted duplicate enabled")
		}
	})
}

type lockGatedStorage struct {
	kernel.Storage
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *lockGatedStorage) Update(f func(*kernel.Base, time.Time) error) error {
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
	return g.Storage.Update(f)
}

func TestServeCanceledWhileWaitingOnStoreLockSkipsMutation(t *testing.T) {
	baseStore := store.Open("")
	gated := &lockGatedStorage{
		Storage: baseStore,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"space_write","arguments":{"name":"CanceledLockWrite"}}}` + "\n"
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, strings.NewReader(req), &out, gated, time.Now)
	}()

	// Wait until Serve is inside Update waiting on the storage lock, then cancel ctx before releasing.
	<-gated.entered
	cancel()
	close(gated.release)

	err := <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Serve err = %v, want context.Canceled", err)
	}
	if out.Len() != 0 {
		t.Fatalf("canceled Serve wrote unexpected response: %q", out.String())
	}
	if err := baseStore.View(func(b *kernel.Base) error {
		if len(b.Spaces) != 0 {
			t.Fatalf("canceled Serve mutated store after lock wait: %d spaces", len(b.Spaces))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type partialErrReader struct {
	payload []byte
	err     error
	sent    bool
}

func (r *partialErrReader) Read(p []byte) (int, error) {
	if r.sent {
		return 0, r.err
	}
	r.sent = true
	n := copy(p, r.payload)
	return n, r.err
}

func TestServeNonEOFReadErrorDoesNotHandlePartialLine(t *testing.T) {
	st := store.Open("")
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"space_write","arguments":{"name":"TruncatedRead"}}}`
	var out bytes.Buffer
	err := Serve(context.Background(), &partialErrReader{payload: []byte(req), err: io.ErrUnexpectedEOF}, &out, st, time.Now)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Serve err = %v, want io.ErrUnexpectedEOF", err)
	}
	if out.Len() != 0 {
		t.Fatalf("Serve wrote response on non-EOF read error: %q", out.String())
	}
	if err := st.View(func(b *kernel.Base) error {
		if len(b.Spaces) != 0 {
			t.Fatalf("Serve mutated store on non-EOF read error: %d spaces", len(b.Spaces))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestServeNilStorageReturnsError(t *testing.T) {
	var out bytes.Buffer
	if err := Serve(context.Background(), strings.NewReader(""), &out, nil, time.Now); err == nil {
		t.Fatal("expected Serve with nil storage to return an error")
	}
}

// TestStrictJSONPropertyModel exercises valid and adversarial JSON mutations
// (duplicate top-level keys, duplicate nested keys, case-folded keys, trailing
// tokens, invalid UTF-8) across deterministic seeds and verifies that no
// malformed payload ever mutates the store while valid payloads stay exact.
func TestStrictJSONPropertyModel(t *testing.T) {
	const (
		seeds = 24
		steps = 40
	)
	coverage := map[string]int{}

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		st := store.Open("")
		s := start(t, st)

		spID := asStr(t, get(t, s.done("space_write", `{"name":"ModelSpace","template":"project","samples":false}`), "id"))
		expectedTasks := map[string]string{}
		seq := 0

		assertModel := func(step int, op string) {
			t.Helper()
			if err := st.View(func(b *kernel.Base) error {
				sp, err := b.Space(spID)
				if err != nil {
					t.Fatalf("seed=%d step=%d op=%s: missing space %s: %v", seed, step, op, spID, err)
				}
				if len(sp.Entities) != len(expectedTasks) {
					t.Fatalf("seed=%d step=%d op=%s: entities=%d want %d", seed, step, op, len(sp.Entities), len(expectedTasks))
				}
				for _, e := range sp.Entities {
					if expectedTasks[e.ID] != e.Title {
						t.Fatalf("seed=%d step=%d op=%s: entity %s title=%q want %q", seed, step, op, e.ID, e.Title, expectedTasks[e.ID])
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}

		for step := 0; step < steps; step++ {
			switch rng.IntN(6) {
			case 0:
				seq++
				title := fmt.Sprintf("Task-%d-%d", seed, seq)
				id := asStr(t, get(t, s.done("entity_write", fmt.Sprintf(
					`{"space":%q,"type":"task","title":%q,"values":{"effort":%d}}`, spID, title, 1+rng.IntN(8))), "id"))
				expectedTasks[id] = title
				coverage["valid_write"]++
				assertModel(step, "valid_write")

			case 1:
				args := fmt.Sprintf(`{"space":%q,"space":%q,"type":"task","title":"DupSpace"}`, spID, spID)
				if s.failed("entity_write", args) == "" {
					t.Fatalf("seed=%d step=%d: duplicate top key accepted", seed, step)
				}
				coverage["dup_top_key_rejected"]++
				assertModel(step, "dup_top_key_rejected")

			case 2:
				args := fmt.Sprintf(`{"space":%q,"type":"task","title":"DupVal","values":{"effort":1,"effort":5}}`, spID)
				if s.failed("entity_write", args) == "" {
					t.Fatalf("seed=%d step=%d: duplicate nested key accepted", seed, step)
				}
				coverage["dup_nested_key_rejected"]++
				assertModel(step, "dup_nested_key_rejected")

			case 3:
				args := fmt.Sprintf(`{"SPACE":%q,"type":"task","title":"Folded"}`, spID)
				if s.failed("entity_write", args) == "" {
					t.Fatalf("seed=%d step=%d: case-folded key accepted", seed, step)
				}
				coverage["case_folded_rejected"]++
				assertModel(step, "case_folded_rejected")

			case 4:
				raw := fmt.Sprintf(`{"space":%q,"type":"task","title":"Trail"} {"extra":1}`, spID)
				var a entityWriteArgs
				if decode(json.RawMessage(raw), &a) == nil {
					t.Fatalf("seed=%d step=%d: trailing token accepted", seed, step)
				}
				coverage["trailing_rejected"]++
				assertModel(step, "trailing_rejected")

			default:
				raw := []byte(fmt.Sprintf("{\"space\":%q,\"type\":\"task\",\"title\":\"Bad\xffUTF8\"}", spID))
				var a entityWriteArgs
				if decode(json.RawMessage(raw), &a) == nil {
					t.Fatalf("seed=%d step=%d: invalid utf8 accepted", seed, step)
				}
				coverage["invalid_utf8_rejected"]++
				assertModel(step, "invalid_utf8_rejected")
			}
		}
		s.finish()
	}

	for _, key := range []string{
		"valid_write",
		"dup_top_key_rejected",
		"dup_nested_key_rejected",
		"case_folded_rejected",
		"trailing_rejected",
		"invalid_utf8_rejected",
	} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous strict JSON model coverage for %q: %v", key, coverage)
		}
	}
	t.Logf("strict json model seeds=%d steps=%d coverage=%v", seeds, steps, coverage)
}
