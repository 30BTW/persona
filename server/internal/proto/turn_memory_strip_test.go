package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTurnMemoryStripHelpers(t *testing.T) {
	legacy := TurnMemoryInjections{{Summary: "Legacy summary", Source: MemoryInjectionSourceLocalKB}}

	// WithoutMemoryInjections is copy-on-write and preserves clean slices without copying.
	clean := []Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: KindText, Text: "clean"}}
	if got := WithoutMemoryInjections(clean); &got[0] != &clean[0] {
		t.Fatal("WithoutMemoryInjections copied clean slice")
	}
	dirty := []Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: KindText, Text: "dirty", MemoryInjections: legacy}}
	stripped := WithoutMemoryInjections(dirty)
	if len(stripped[0].MemoryInjections) != 0 || stripped[0].Text != "dirty" {
		t.Fatalf("WithoutMemoryInjections = %+v", stripped[0])
	}
	if len(dirty[0].MemoryInjections) != 1 {
		t.Fatal("WithoutMemoryInjections mutated caller slice")
	}

	// TurnOrigin.WithoutMemoryInjections strips even when Complete is false.
	op := dirty[0]
	inc := &TurnOrigin{Complete: false, Opening: &op, UserItems: []Item{op}, BriefItems: []Item{op}}
	incClean := inc.WithoutMemoryInjections()
	if incClean.Complete || len(incClean.Opening.MemoryInjections) != 0 || len(incClean.UserItems[0].MemoryInjections) != 0 || len(incClean.BriefItems[0].MemoryInjections) != 0 {
		t.Fatalf("incomplete TurnOrigin.WithoutMemoryInjections = %+v", incClean)
	}
	if len(inc.Opening.MemoryInjections) != 1 {
		t.Fatal("TurnOrigin.WithoutMemoryInjections mutated receiver")
	}

	// JSON strippers handle unicode-escaped keys and empty items with populated turn_origin.
	raw := json.RawMessage(`{"items":[],"\u0074urn_origin":{"complete":true,"opening":{"id":"u1#0","text":"hi","\u006demory_injections":[{"summary":"secret","source":"local_kb"}]}}}`)
	out, changed := StripSessionItemsPayloadMemoryInjectionsJSON(raw)
	if !changed {
		t.Fatal("expected StripSessionItemsPayloadMemoryInjectionsJSON to report change")
	}
	if strings.Contains(string(out), "memory_injections") || strings.Contains(string(out), "secret") {
		t.Fatalf("stripped JSON leaked capsule: %s", out)
	}
	if !strings.Contains(string(out), `"hi"`) {
		t.Fatalf("stripped JSON altered text: %s", out)
	}
}
