package codex

import (
	"encoding/json"
	"testing"
)

func TestVisitorReadOnly(t *testing.T) {
	for _, policy := range []string{`{}`, `{"approvalPolicy":"never"}`, `{"approvalPolicy":"never","sandbox":{"type":"workspaceWrite"}}`, `{"approvalPolicy":"on-request","sandbox":{"type":"readOnly"}}`} {
		r := OpenAssistantReply()
		if err := json.Unmarshal([]byte(policy), r); err != nil {
			t.Fatal(err)
		}
		if r.VisitorReadOnly() {
			t.Errorf("accepted %s", policy)
		}
	}
}
