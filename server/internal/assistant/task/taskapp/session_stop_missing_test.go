package taskapp_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestSessionStopMissingProofMatchesReconcile compares the stop proof's missing-session verdict with the
// reconcile package's session.info classifier on every error input from the session stop probe table.
//
// It lives in the external test package because inboxreconcile's production imports reach taskapp through
// logicalhistory; importing inboxreconcile from package taskapp itself would close that cycle.
func TestSessionStopMissingProofMatchesReconcile(t *testing.T) {
	notFound := func(data string) error { return &rpc.Error{Code: proto.CodeNotFound, Data: json.RawMessage(data)} }
	proof := `{"session_id":"worker","confirmed_stopped":true}`
	for _, tc := range []struct {
		name    string
		err     error
		missing bool
	}{
		{"retained launch", nil, false},
		{"archived", nil, false},
		{"old info", nil, false},
		{"old unavailable", nil, false},
		{"old no transcript", notFound(`{"reason":"no_transcript"}`), false},
		{"no transcript with extra data", notFound(`{"reason":"no_transcript","confirmed_stopped":true}`), false},
		{"unknown", notFound(`{"reason":"unknown_session"}`), true},
		{"confirmed missing", notFound(`{"confirmed_missing":true}`), true},
		{"retryable missing", notFound(`{"confirmed_missing":true,"retryable":true}`), false},
		{"ambiguous reason", notFound(`{"reason":"unknown_session","confirmed_missing":false}`), false},
		{"pending input", nil, false},
		{"no read access", nil, false},
		{"uncoded", errors.New("session not found"), false},
		{"runtime away", &rpc.Error{Code: "runtime_away", Data: json.RawMessage(proof)}, false},
		{"timeout", context.DeadlineExceeded, false},
		{"mismatched", nil, false},
		{"mismatched history", nil, false},
		{"contradiction", nil, false},
		{"malformed", nil, false},
		{"reconnect", nil, false},
		{"stale", nil, false},
		{"cancelled", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskapp.SessionConfirmedMissing(tc.err); got != tc.missing {
				t.Fatalf("taskapp.SessionConfirmedMissing(%v) = %v, want %v", tc.err, got, tc.missing)
			}
			if got := inboxreconcile.SessionInfoConfirmedMissing(tc.err); got != tc.missing {
				t.Fatalf("inboxreconcile.SessionInfoConfirmedMissing(%v) = %v, want %v", tc.err, got, tc.missing)
			}
		})
	}
}
