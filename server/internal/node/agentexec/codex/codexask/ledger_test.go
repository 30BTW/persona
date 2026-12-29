package codexask

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestLedgerForgetsOnlyTheEndedTurn(t *testing.T) {
	var l Ledger[string]
	for id, params := range map[string]string{`"a"`: `{"turnId":"turn-1"}`, `"b"`: `{"turnId":"turn-2"}`, `3`: `{"message":"no turn"}`} {
		l.Asked(id, json.RawMessage(params), id)
	}
	if ids := l.TurnCompleted(json.RawMessage(`{"turn":{}}`)); len(ids) != 0 {
		t.Fatalf("a notification without a turn dropped %v", ids)
	}
	ids := l.TurnCompleted(json.RawMessage(`{"turn":{"id":"turn-1","status":"interrupted"}}`))
	if !slices.Equal(ids, []string{`"a"`}) || len(l.Pending()) != 2 {
		t.Fatalf("dropped %v, left %+v", ids, l.Pending())
	}
	if !l.Stale([]byte(`{"id":"a","result":{}}`)) {
		t.Fatal("an answer to the ended turn would still be written")
	}
	if l.Stale([]byte(`{"id":"b","result":{}}`)) || l.Stale([]byte(`{"id":7,"method":"turn/start"}`)) {
		t.Fatal("a live answer or a request of the node's own was held back")
	}
	if l.Wrote([]byte(`{"id":"b","result":{}}`)); l.Open(`"b"`) || !l.Open(`3`) {
		t.Fatalf("after the answer: %+v", l.Pending())
	}
}
