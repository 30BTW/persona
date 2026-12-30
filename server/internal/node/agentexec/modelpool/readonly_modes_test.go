package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// codexPathFake is a Codex session outside the app-server, which takes no permission change at all.
type codexPathFake struct{ *liveModeUpdateFake }

func (codexPathFake) HasCodexPath(string) bool { return true }

func (codexPathFake) Refuse(code, message string, data json.RawMessage) error {
	return &rpc.Error{Code: code, Message: message, Data: data}
}

func (codexPathFake) RefuseI18n(_ context.Context, code, key string, data json.RawMessage) error {
	return &rpc.Error{Code: code, Message: key, Data: data}
}

func TestUpdateModesExplainsOnlyReadonlyPermissionChanges(t *testing.T) {
	for _, tc := range []struct {
		name, mode, effort string
		readonly, explains bool
	}{
		{name: "read-only dispatch", mode: proto.ModeBypass, readonly: true, explains: true},
		{name: "read-only dispatch, effort alone", effort: "high", readonly: true},
		{name: "writable session", mode: proto.ModeBypass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := codexPathFake{&liveModeUpdateFake{dispatchReadonly: tc.readonly}}
			err := UpdateModes(t.Context(), "s1", tc.mode, tc.effort, nil, nil, nil, nil, f, f)
			refused, ok := errors.AsType[*rpc.Error](err)
			if !ok || refused.Code != proto.CodeModesUnsupported || !strings.Contains(string(refused.Data), `"delivered":"none"`) {
				t.Fatalf("refusal = %#v, want %s with delivered none", err, proto.CodeModesUnsupported)
			}
			if got := refused.Message == "rpc-errors.session_modes_readonly"; got != tc.explains {
				t.Errorf("message = %q, want the read-only text %t", refused.Message, tc.explains)
			}
			if got := strings.Contains(string(refused.Data), `"dispatch_readonly":true`); got != tc.explains {
				t.Errorf("data = %s, want dispatch_readonly %t", refused.Data, tc.explains)
			}
		})
	}
}

func TestModeChangeRefusalNamesWhoMayNotChange(t *testing.T) {
	const visitorCode, routerCode, readonlyCode = "visitor_session", assistantwire.CodeRouterPermissionUnsupported, proto.CodeModesUnsupported
	for _, tc := range []struct {
		name, mode                       string
		visitor, router, readonly, guest bool
		want                             string
	}{
		{name: "nobody special", mode: proto.ModeBypass},
		{name: "no permission change", visitor: true, router: true, readonly: true},
		{name: "visitor", mode: proto.ModeBypass, visitor: true, want: visitorCode},
		{name: "visitor back to default", mode: proto.ModeDefault, visitor: true},
		{name: "router", mode: "acceptEdits", router: true, want: routerCode},
		{name: "router back to default", mode: proto.ModeDefault, router: true},
		{name: "read-only dispatch", mode: proto.ModeBypass, readonly: true, want: readonlyCode},
		{name: "read-only dispatch to default", mode: proto.ModeDefault, readonly: true, want: readonlyCode},
		{name: "read-only visitor", mode: proto.ModeBypass, visitor: true, readonly: true, want: visitorCode},
		{name: "guest", mode: proto.ModeBypass, readonly: true, guest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			is := func(yes bool) func(string) bool { return func(id string) bool { return yes && id == "s1" } }
			// The port's own, wider answer is not asked: it also covers a read-only parent.
			f := codexPathFake{&liveModeUpdateFake{dispatchReadonly: !tc.readonly}}
			err := ModeChangeRefusal(t.Context(), f, "s1", tc.mode, tc.guest, is(tc.visitor), is(tc.router), is(tc.readonly))
			refused, _ := errors.AsType[*rpc.Error](err)
			if got := refused != nil; got != (tc.want != "") || got && refused.Code != tc.want {
				t.Fatalf("refusal = %v, want code %q", err, tc.want)
			}
			if refused != nil && strings.Contains(string(refused.Data), `"dispatch_readonly":true`) != (tc.want == readonlyCode) {
				t.Errorf("data = %s: only the read-only refusal is marked", refused.Data)
			}
		})
	}
}

// A guest keeps its own rule; a read-only dispatch is no longer blamed on it (#46122).
func TestRestartRefusalNamesItsReason(t *testing.T) {
	guest := errors.New("a guest conversation runs on Claude Code only")
	if err := RestartRefusal(true, guest); !errors.Is(err, guest) {
		t.Errorf("guest: %v", err)
	}
	if err := RestartRefusal(false, guest); err == nil || errors.Is(err, guest) || !strings.Contains(err.Error(), "read-only") || !strings.Contains(err.Error(), "readonly: false") {
		t.Errorf("read-only dispatch: %v, want its own reason and the next step", err)
	}
}
