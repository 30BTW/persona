package imessage

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestManagerStatusSanitizesUnicodeLineSeparatorsInMachineName holds the manager program's status boundary to the
// display-name sanitizer: a name from the machines API cannot inject U+2028/U+2029 line breaks into Account or Via.
func TestManagerStatusSanitizesUnicodeLineSeparatorsInMachineName(t *testing.T) {
	lineSep := string(rune(0x2028))
	paraSep := string(rune(0x2029))
	prog := ManagerProgram()
	h := exttest.Start(t, prog.Manifest, exttest.Serve(t, prog), json.RawMessage(`{"machines":["node-a"]}`))
	h.Answer("machines.status", func(raw json.RawMessage) (any, error) {
		return json.RawMessage(`{"machine_id":"node-a","name":"node-a` + lineSep + `box-1` + paraSep + `","exists":true,"online":true,"node_online":true,"pending":false}`), nil
	})
	h.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		return nil, &ext.Error{Code: "offline", Message: "offline"}
	})

	var st wire.ConnectorStatus
	if err := h.Call("connector.status", wire.ConnectorParams{Contribution: ID}, &st); err != nil {
		t.Fatalf("connector.status: %v", err)
	}
	if st.Account != "node-a box-1" {
		t.Fatalf("status.Account = %q, want the sanitized display name", st.Account)
	}
	if !strings.HasPrefix(st.Via, st.Account) {
		t.Fatalf("status.Via = %q does not start with sanitized account %q", st.Via, st.Account)
	}
	if strings.ContainsAny(st.Account+st.Via, lineSep+paraSep) {
		t.Fatalf("status kept a Unicode line separator: account=%q via=%q", st.Account, st.Via)
	}
}
