package memoryrpc

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDecodePageKeepsTodoClosedEndOnBadRefType(t *testing.T) {
	decode := func(when string) (wire.MemoryWhen, bool, map[string]int) {
		t.Helper()
		raw := json.RawMessage(`{"entries":[{"id":"e1","text":"rule","status":"active","when":` + when + `}],"tagged":true,"has_more":false}`)
		var drops map[string]int
		page, err := DecodePage(raw, 1<<20, &drops)
		if err != nil {
			t.Fatalf("DecodePage: %v", err)
		}
		if len(page.Entries) != 1 || page.Entries[0].When == nil {
			return wire.MemoryWhen{}, false, drops
		}
		return *page.Entries[0].When, true, drops
	}

	when, ok, drops := decode(`{"mode":"limited","end":{"event":"todo_closed","ref":123}}`)
	if !ok || when.End == nil || when.End.Event != "todo_closed" || when.End.Ref != "" {
		t.Fatalf("bad ref lost the explicit close event: ok=%v when=%+v", ok, when)
	}
	if drops["when/json_type"] != 1 || len(drops) != 1 {
		t.Fatalf("bad ref drops = %v, want one when/json_type", drops)
	}

	when, ok, drops = decode(`{"mode":"limited","start":123}`)
	if ok || drops["when/json_type"] != 1 || len(drops) != 1 {
		t.Fatalf("ordinary bad type changed: ok=%v when=%+v drops=%v", ok, when, drops)
	}

	when, ok, drops = decode(`{"mode":"limited","end":{"event":"todo_closed","ref":"todo-1"}}`)
	if !ok || when.End == nil || when.End.Event != "todo_closed" || when.End.Ref != "todo-1" || len(drops) != 0 {
		t.Fatalf("valid close event changed: ok=%v when=%+v drops=%v", ok, when, drops)
	}
}
