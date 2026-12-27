package remotedriver

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func rev(v int64) *int64 { return &v }

// What a close sends, field by field: an empty one is left out, except a non-nil expected revision of 0, which is a
// version the owner must check. The fields appear in the same order the sorted map used to encode them.
func TestCloseRequest(t *testing.T) {
	for _, c := range []struct {
		name string
		req  agentexec.CloseRequest
		sent string // beside session_id
	}{
		{"plain", agentexec.CloseRequest{Source: "session_close", Reason: "close"},
			`{"reason":"close","source":"session_close"}`},
		{"nothing said", agentexec.CloseRequest{}, `{}`},
		{"forced", agentexec.CloseRequest{Force: true, Source: "session_close", Reason: "force_close"},
			`{"force":true,"reason":"force_close","source":"session_close"}`},
		{"forced with the questions the user saw", agentexec.CloseRequest{
			Force: true, ExpectedRev: rev(7), InteractionID: wireids.InteractionID("q-1"),
			InteractionIDs: []wireids.InteractionID{"q-1", "q-2"}, Source: "session_close", Reason: "force_close"},
			`{"expected_rev":7,"force":true,"interaction_id":"q-1","interaction_ids":["q-1","q-2"],"reason":"force_close","source":"session_close"}`},
		{"forced with a zero revision", agentexec.CloseRequest{Force: true, ExpectedRev: rev(0)},
			`{"expected_rev":0,"force":true}`},
		{"idle recycle", agentexec.CloseRequest{Idle: true, ExpectedRev: rev(3), ExpectedUpdatedAt: "2100-01-01T00:00:00Z", Source: "session_close", Reason: "idle_retire"},
			`{"expected_rev":3,"expected_updated_at":"2100-01-01T00:00:00Z","idle_retire":true,"reason":"idle_retire","source":"session_close"}`},
		{"idle recycle with a zero revision", agentexec.CloseRequest{Idle: true, ExpectedRev: rev(0)},
			`{"expected_rev":0,"idle_retire":true}`},
		{"idle without a revision sends no revision", agentexec.CloseRequest{Idle: true}, `{"idle_retire":true}`},
		{"the rollback close names only its source and reason", agentexec.CloseRequest{Source: "startup_rollback", Reason: "unattested_session"},
			`{"reason":"unattested_session","source":"startup_rollback"}`},
		{"a cursor close is the session alone", agentexec.CloseRequest{}, `{}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := newFakeConn()
			if _, err := New(conn, Capabilities{}).Close(t.Context(), testBinding(), c.req); err != nil {
				t.Fatal(err)
			}
			calls := conn.snapshot()
			if len(calls) != 1 || calls[0].method != methodClose {
				t.Fatalf("calls %+v", calls)
			}
			var got, want map[string]any
			sent, _ := json.Marshal(calls[0].params)
			if err := json.Unmarshal(sent, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(c.sent), &want); err != nil {
				t.Fatal(err)
			}
			want["session_id"] = "sess-1"
			if !reflect.DeepEqual(got, want) {
				t.Errorf("sent %s, want %v", sent, want)
			}
		})
	}
}

// The retirement token is read trimmed; an answer without one, or one that cannot be read, gives an empty token.
func TestCloseAnswer(t *testing.T) {
	for answer, want := range map[string]string{
		``:                                     "",
		`null`:                                 "",
		`{}`:                                   "",
		`{"ok":true}`:                          "",
		`{"ok":false}`:                         "",
		`{"ok":true,"retirement_token":"t-1"}`: "t-1",
		`{"retirement_token":"  t-1  "}`:       "t-1",
		`{"retirement_token":7}`:               "",
		`"fine"`:                               "",
	} {
		conn := newFakeConn()
		conn.handler = func(_ context.Context, _ string, _, out any) error {
			if answer == "" {
				return nil
			}
			return json.Unmarshal([]byte(answer), out)
		}
		got, err := New(conn, Capabilities{}).Close(t.Context(), testBinding(), agentexec.CloseRequest{})
		if err != nil || got.RetirementToken != want {
			t.Errorf("%q: %+v, %v, want token %q", answer, got, err, want)
		}
	}
}

// A close's error is the one the connection returned, the same value, not wrapped or classified, and it is asked
// once. The capability is the caller's gate, as for send and interrupt.
func TestCloseKeepsTheError(t *testing.T) {
	for _, want := range []error{
		&rpc.Error{Code: "busy", Message: "not now", Data: json.RawMessage(`{"retry":true}`)},
		&rpc.Error{Code: CodeUnsupported}, &rpc.Error{Code: CodeRuntimeAway},
		rpc.ErrDropped, rpc.ErrClosed, io.EOF, context.DeadlineExceeded,
	} {
		conn := newFakeConn()
		conn.handler = func(context.Context, string, any, any) error { return want }
		got, err := New(conn, Capabilities{}).Close(t.Context(), testBinding(), agentexec.CloseRequest{})
		if err != want || got != (agentexec.CloseAnswer{}) {
			t.Errorf("got %+v, %v, want the error %v itself", got, err, want)
		}
		if calls := conn.snapshot(); len(calls) != 1 || calls[0].method != methodClose {
			t.Errorf("%v: calls %+v", want, calls)
		}
	}
}
