package node

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFileThumbRefusesICloud(t *testing.T) {
	n, _ := writeNode(t)
	_, err := n.handleMethod(t.Context(), "file.thumb", json.RawMessage(`{"path":"/Users/x/Library/Mobile Documents/a.png"}`))
	if err == nil || !strings.Contains(err.Error(), "iCloud") {
		t.Fatalf("err = %v", err)
	}
}
