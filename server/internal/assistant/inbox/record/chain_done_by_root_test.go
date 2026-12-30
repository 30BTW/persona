package record

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestInboxOldDoneChainOmitsBy(t *testing.T) {
	raw, err := json.Marshal(InboxChainEntry{Kind: ChainDone})
	if err != nil || bytes.Contains(raw, []byte(`"by"`)) {
		t.Fatalf("old done entry JSON=%s, err=%v", raw, err)
	}
}
