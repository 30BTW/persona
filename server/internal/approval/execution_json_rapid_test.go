package approval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func rapidExecutionJSONValue(t *rapid.T, depth int) any {
	if depth <= 0 {
		switch rapid.IntRange(0, 3).Draw(t, "scalar_kind") {
		case 0:
			return rapid.StringMatching(`[a-z0-9 ]{0,8}`).Draw(t, "string")
		case 1:
			return rapid.Bool().Draw(t, "bool")
		case 2:
			return nil
		default:
			return rapidExecutionNumber(t)
		}
	}
	switch rapid.IntRange(0, 5).Draw(t, "value_kind") {
	case 0:
		return rapid.StringMatching(`[a-z0-9 ]{0,8}`).Draw(t, "string")
	case 1:
		return rapid.Bool().Draw(t, "bool")
	case 2:
		return nil
	case 3:
		return rapidExecutionNumber(t)
	case 4:
		n := rapid.IntRange(0, 4).Draw(t, "array_len")
		out := make([]any, n)
		for i := range out {
			out[i] = rapidExecutionJSONValue(t, depth-1)
		}
		return out
	default:
		n := rapid.IntRange(0, 4).Draw(t, "object_len")
		out := make(map[string]any, n)
		for range n {
			key := rapid.SampledFrom([]string{"a", "b", "value", "count"}).Draw(t, "object_key")
			out[key] = rapidExecutionJSONValue(t, depth-1)
		}
		return out
	}
}

func rapidExecutionNumber(t *rapid.T) json.Number {
	switch rapid.IntRange(0, 4).Draw(t, "number_kind") {
	case 0:
		return json.Number(fmt.Sprintf("%d", rapid.Int64Range(-100000, 100000).Draw(t, "integer")))
	case 1:
		return json.Number(fmt.Sprintf("%d.00", rapid.Int64Range(-1000, 1000).Draw(t, "integral_decimal")))
	case 2:
		return json.Number(fmt.Sprintf("%d.%02d",
			rapid.Int64Range(-1000, 1000).Draw(t, "decimal_base"), rapid.IntRange(0, 99).Draw(t, "decimal_fraction")))
	case 3:
		return json.Number(fmt.Sprintf("%de%d",
			rapid.Int64Range(-100000, 100000).Draw(t, "exponent_base"), rapid.IntRange(-20, 20).Draw(t, "exponent")))
	default:
		return json.Number(fmt.Sprintf("%d.%de%d",
			rapid.IntRange(1, 99).Draw(t, "mantissa"), rapid.IntRange(0, 9).Draw(t, "fraction"),
			rapid.IntRange(-20, 20).Draw(t, "scaled_exponent")))
	}
}

// jsonbIntegerReadback mimics PostgreSQL JSONB's observable number spelling for
// integers: 1e1 becomes 10 and 9e2 becomes 900. Non-integers are left alone.
func jsonbIntegerReadback(value any) any {
	switch v := value.(type) {
	case json.Number:
		r, ok := new(big.Rat).SetString(v.String())
		if ok && r.IsInt() {
			return json.Number(r.Num().String())
		}
		return v
	case []any:
		for i := range v {
			v[i] = jsonbIntegerReadback(v[i])
		}
	case map[string]any:
		for key, item := range v {
			v[key] = jsonbIntegerReadback(item)
		}
	}
	return value
}

func decodeExecutionJSON(t *rapid.T, raw json.RawMessage) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

func requireSameJSONValue(t *rapid.T, got, want any, path string) {
	t.Helper()
	switch w := want.(type) {
	case json.Number:
		g, ok := got.(json.Number)
		if !ok {
			t.Fatalf("%s: got %T, want number %s", path, got, w)
		}
		gr, gok := new(big.Rat).SetString(g.String())
		wr, wok := new(big.Rat).SetString(w.String())
		if !gok || !wok || gr.Cmp(wr) != 0 {
			t.Fatalf("%s: number %s != %s", path, g, w)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			t.Fatalf("%s: got %#v, want array %#v", path, got, w)
		}
		for i := range w {
			requireSameJSONValue(t, g[i], w[i], fmt.Sprintf("%s[%d]", path, i))
		}
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok || len(g) != len(w) {
			t.Fatalf("%s: got %#v, want object %#v", path, got, w)
		}
		for key, wantItem := range w {
			gotItem, found := g[key]
			if !found {
				t.Fatalf("%s.%s: missing key", path, key)
			}
			requireSameJSONValue(t, gotItem, wantItem, path+"."+key)
		}
	default:
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %#v, want %#v", path, got, want)
		}
	}
}

func TestRapidDurableExecutionJSONPreservesValuesAndIdentity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		value := rapidExecutionJSONValue(t, 4)
		raw, err := json.Marshal(map[string]any{"value": value})
		if err != nil {
			t.Fatalf("marshal generated args: %v", err)
		}
		d, err := NewDurable(FamilyExtConnector, "sample_write", raw)
		if err != nil {
			t.Fatalf("NewDurable(%s): %v", raw, err)
		}
		d, err = d.WithMeta(map[string]any{"value": value})
		if err != nil {
			t.Fatalf("WithMeta: %v", err)
		}
		canonicalArgs := mustCanonical(t, raw)
		canonicalMeta := mustCanonical(t, mustMarshalRapidMeta(t, map[string]any{"value": value}))

		// Stored identity and execution values agree before a restart.
		if got := mustCanonical(t, d.CanonicalArgs()); !bytes.Equal(got, canonicalArgs) {
			t.Fatalf("args identity changed: %s != %s", got, canonicalArgs)
		}
		if got := mustCanonical(t, d.Meta()); !bytes.Equal(got, canonicalMeta) {
			t.Fatalf("meta identity changed: %s != %s", got, canonicalMeta)
		}
		requireSameJSONValue(t, decodeExecutionJSON(t, d.CanonicalArgs()), decodeExecutionJSON(t, canonicalArgs), "args")
		requireSameJSONValue(t, decodeExecutionJSON(t, d.Meta()), decodeExecutionJSON(t, canonicalMeta), "meta")

		envelope, err := json.Marshal(d)
		if err != nil {
			t.Fatalf("marshal durable: %v", err)
		}
		var stored durableWire
		if err := json.Unmarshal(envelope, &stored); err != nil {
			t.Fatalf("decode stored envelope: %v", err)
		}
		if !bytes.Equal(stored.CanonicalArgs, canonicalArgs) || !bytes.Equal(stored.Meta, canonicalMeta) {
			t.Fatalf("stored bytes changed: args %s meta %s", stored.CanonicalArgs, stored.Meta)
		}

		// JSONB reads integers back as ordinary decimal numbers; decoding the
		// envelope must canonicalize them and execution must still see the value.
		readback := decodeExecutionJSON(t, envelope)
		readback = jsonbIntegerReadback(readback)
		rewritten, err := json.Marshal(readback)
		if err != nil {
			t.Fatalf("marshal JSONB-style readback: %v", err)
		}
		var restored Durable
		if err := json.Unmarshal(rewritten, &restored); err != nil {
			t.Fatalf("unmarshal readback %s: %v", rewritten, err)
		}
		if got := mustCanonical(t, restored.CanonicalArgs()); !bytes.Equal(got, canonicalArgs) {
			t.Fatalf("restored args identity changed: %s != %s", got, canonicalArgs)
		}
		if got := mustCanonical(t, restored.Meta()); !bytes.Equal(got, canonicalMeta) {
			t.Fatalf("restored meta identity changed: %s != %s", got, canonicalMeta)
		}
		requireSameJSONValue(t, decodeExecutionJSON(t, restored.CanonicalArgs()), decodeExecutionJSON(t, raw), "restored args")
		requireSameJSONValue(t, decodeExecutionJSON(t, restored.Meta()), decodeExecutionJSON(t, raw), "restored meta")

		reStored, err := json.Marshal(restored)
		if err != nil {
			t.Fatalf("re-marshal restored: %v", err)
		}
		var restoredWire durableWire
		if err := json.Unmarshal(reStored, &restoredWire); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(restoredWire.CanonicalArgs, canonicalArgs) || !bytes.Equal(restoredWire.Meta, canonicalMeta) {
			t.Fatalf("readback rewrote stored identity: %s", reStored)
		}
	})
}

func TestRapidExecutionJSONIsStableAndMatchesStorageReadback(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		value := rapidExecutionJSONValue(t, 4)
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal generated value: %v", err)
		}
		once := ExecutionJSON(raw)
		twice := ExecutionJSON(once)
		if !bytes.Equal(once, twice) {
			t.Fatalf("ExecutionJSON not idempotent:\n once=%s\ntwice=%s", once, twice)
		}

		d, err := NewDurable(FamilyExtSetting, "persona_settings", raw)
		if err != nil {
			t.Fatalf("NewDurable(%s): %v", raw, err)
		}
		envelope, err := json.Marshal(d)
		if err != nil {
			t.Fatalf("marshal durable: %v", err)
		}
		readback := decodeExecutionJSON(t, envelope)
		readback = jsonbIntegerReadback(readback)
		rewritten, err := json.Marshal(readback)
		if err != nil {
			t.Fatalf("marshal JSONB-style readback: %v", err)
		}
		var restored Durable
		if err := json.Unmarshal(rewritten, &restored); err != nil {
			t.Fatalf("unmarshal readback %s: %v", rewritten, err)
		}
		if got := restored.CanonicalArgs(); !bytes.Equal(got, once) {
			t.Fatalf("restored execution form %s != ExecutionJSON(%s) %s", got, raw, once)
		}
		requireSameJSONValue(t, decodeExecutionJSON(t, once), decodeExecutionJSON(t, raw), "value")
	})
}

func TestExecutionNumberBoundary(t *testing.T) {
	for _, tc := range []struct{ number, want string }{
		{"1e1", "10"},
		{"1.5e1", "15"},
		{"9e2", "900"},
		{"-1.5e1", "-15"},
		{"1.5", "1.5"},
		{"5e-1", "0.5"},
		{"2.4e4", "24000"},
		{"1.23e-2", "0.0123"},
		{"1e100", "1" + strings.Repeat("0", 100)},
		{"1e101", "1e101"},
		{"1e1000000", "1e1000000"},
	} {
		got := executionNumber(json.Number(tc.number))
		if string(got) != tc.want {
			t.Errorf("executionNumber(%s) = %s, want %s", tc.number, got, tc.want)
		}
	}
}
