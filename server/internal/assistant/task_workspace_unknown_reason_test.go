//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// A failed node RPC at the workspace call boundary must surface as operation_unknown carrying the RPC cause in Reason,
// not a reason-less code that cannot distinguish a timeout from a closed connection (#21297). Reverting the
// FailureReason(..., err) line makes Reason empty and this test fails.
func TestBackendWorkspaceCallUnknownCarriesReason(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newKBService(t, f)
	wantCause := "rpc: connection closed while session.start was in flight"
	f.answerNode(taskworkspace.MethodPrefix+"acquire", func(string, json.RawMessage) (any, error) {
		return nil, errors.New(wantCause)
	})

	req := taskworkspace.Request{WorkspaceID: "ws_reason", OperationID: "op_reason"}
	req.Plan.RootPath = "/example/ws"
	req.Plan.Source.MachineID = "server"
	_, err := s.backendWorkspaceCall(t.Context(), "acquire", req)
	var p *taskworkspace.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *taskworkspace.Problem, got %T %v", err, err)
	}
	if p.Code != "operation_unknown" {
		t.Fatalf("code = %q", p.Code)
	}
	if !strings.Contains(p.Reason, wantCause) {
		t.Fatalf("operation_unknown lost the underlying cause: reason=%q", p.Reason)
	}
	if !strings.Contains(p.Error(), wantCause) {
		t.Fatalf("Error() should include the cause, got %q", p.Error())
	}
}
