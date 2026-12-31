package devices

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type workDirNode struct {
	mu      sync.Mutex
	methods []string
	params  []json.RawMessage
	state   proto.MachineWorkDirState
	fail    error
}

func workDirTestMachine(t *testing.T, h *Devices, id string, caps []string) (*Machine, *workDirNode) {
	t.Helper()
	n := &workDirNode{}
	handle := func(_ context.Context, method string, params json.RawMessage) (any, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		switch method {
		case proto.MethodMachineWorkDirGet, proto.MethodMachineWorkDirSet:
			n.methods = append(n.methods, method)
			n.params = append(n.params, params)
			if n.fail != nil {
				return nil, n.fail
			}
			return n.state, nil
		case "node.configure":
			return map[string]any{}, nil
		}
		return nil, &rpc.Error{Message: "unknown method " + method}
	}
	return readTestMachine(t, h, id, caps, "linux", handle), n
}

func TestWorkDirRoutesHappyPathAndReset(t *testing.T) {
	h := newTestDevices(t)
	_, n := workDirTestMachine(t, h, "box", nodeproto.Announced)
	mux := h.Handler(http.NotFoundHandler())

	n.state = proto.MachineWorkDirState{Effective: "/home/alice/.persona", Source: proto.WorkDirSourceDefault}
	code, out := clipCall(t, mux, "GET", "/api/v1/machines/box/work-dir", "", "answer")
	if code != http.StatusOK || out["effective"] != "/home/alice/.persona" || out["source"] != "default" {
		t.Fatalf("GET = %d %v", code, out)
	}

	n.state = proto.MachineWorkDirState{Effective: "/home/alice/.persona", Pending: "/mnt/data/persona-work", Source: proto.WorkDirSourceDefault}
	code, out = clipCall(t, mux, "PUT", "/api/v1/machines/box/work-dir", `{"path":"/mnt/data/persona-work"}`, "full")
	if code != http.StatusOK || out["pending"] != "/mnt/data/persona-work" {
		t.Fatalf("PUT set = %d %v", code, out)
	}
	var sent proto.MachineWorkDirSetParams
	if err := json.Unmarshal(n.params[1], &sent); err != nil || sent.Path != "/mnt/data/persona-work" {
		t.Fatalf("node set params = %s (%v)", n.params[1], err)
	}

	n.state = proto.MachineWorkDirState{Effective: "/mnt/data/persona-work", Pending: "/home/alice/.persona", Source: proto.WorkDirSourceSetting}
	code, out = clipCall(t, mux, "PUT", "/api/v1/machines/box/work-dir", `{"path":""}`, "full")
	if code != http.StatusOK || out["pending"] != "/home/alice/.persona" {
		t.Fatalf("PUT reset = %d %v", code, out)
	}
	if !slices.Equal(n.methods, []string{proto.MethodMachineWorkDirGet, proto.MethodMachineWorkDirSet, proto.MethodMachineWorkDirSet}) {
		t.Fatalf("node methods = %v", n.methods)
	}
}

func TestWorkDirRoutesAuthValidationAndErrorMapping(t *testing.T) {
	h := newTestDevices(t)
	_, n := workDirTestMachine(t, h, "box", nodeproto.Announced)
	_, _ = workDirTestMachine(t, h, "old", slices.DeleteFunc(slices.Clone(nodeproto.Announced), func(c string) bool { return c == nodeproto.WorkDirSetting }))
	off, _ := workDirTestMachine(t, h, "off", nodeproto.Announced)
	off.online = false
	slow, _ := workDirTestMachine(t, h, "slow", nodeproto.Announced)
	slow.online, slow.err = false, "context deadline exceeded"
	mux := h.Handler(http.NotFoundHandler())

	huge := `{"path":"` + strings.Repeat("a", workDirBodyLimit) + `"}`
	for _, tc := range []struct {
		method, path, body, role string
		status                   int
		code                     string
	}{
		{"PUT", "/api/v1/machines/box/work-dir", `{"path":"/mnt/work"}`, "answer", http.StatusForbidden, proto.CodeReadOnly},
		{"PUT", "/api/v1/machines/box/work-dir", `{"path":"/mnt/work"}`, "extension", http.StatusForbidden, proto.CodeReadOnly},
		{"PUT", "/api/v1/machines/box/work-dir", `{}`, "full", http.StatusBadRequest, "bad_request"},
		{"PUT", "/api/v1/machines/box/work-dir", `{"path":"/mnt/work","x":1}`, "full", http.StatusBadRequest, "bad_request"},
		{"PUT", "/api/v1/machines/box/work-dir", `not-json`, "full", http.StatusBadRequest, "bad_request"},
		{"PUT", "/api/v1/machines/box/work-dir", `{"path":"/mnt/work"}{"extra":1}`, "full", http.StatusBadRequest, "bad_request"},
		{"PUT", "/api/v1/machines/box/work-dir", huge, "full", http.StatusBadRequest, "bad_request"},
		{"GET", "/api/v1/machines/old/work-dir", "", "full", http.StatusConflict, proto.CodeNodeOutdated},
		{"PUT", "/api/v1/machines/old/work-dir", `{"path":"/mnt/work"}`, "full", http.StatusConflict, proto.CodeNodeOutdated},
		{"GET", "/api/v1/machines/off/work-dir", "", "full", http.StatusServiceUnavailable, devicewire.CodeMachineOffline},
		{"PUT", "/api/v1/machines/off/work-dir", `{"path":"/mnt/work"}`, "full", http.StatusServiceUnavailable, devicewire.CodeMachineOffline},
		{"GET", "/api/v1/machines/slow/work-dir", "", "full", http.StatusGatewayTimeout, devicewire.CodeDeadline},
	} {
		code, out := clipCall(t, mux, tc.method, tc.path, tc.body, tc.role)
		if code != tc.status || out["code"] != tc.code {
			t.Errorf("%s %s (%s): got %d %v, want %d %q", tc.method, tc.path, tc.role, code, out, tc.status, tc.code)
		}
	}
	if len(n.methods) != 0 {
		t.Fatalf("refused requests must not reach the node: %v", n.methods)
	}

	for _, ec := range []struct {
		rpcCode proto.WorkDirErrorCode
		status  int
	}{
		{proto.WorkDirErrEnvOverride, http.StatusConflict},
		{proto.WorkDirErrUNCNotAllowed, http.StatusBadRequest},
		{proto.WorkDirErrInvalidPath, http.StatusBadRequest},
		{proto.WorkDirErrNotFound, http.StatusBadRequest},
		{proto.WorkDirErrNotDirectory, http.StatusBadRequest},
		{proto.WorkDirErrNotEmpty, http.StatusConflict},
		{proto.WorkDirErrInvalidConfig, http.StatusInternalServerError},
		{proto.WorkDirErrWriteFailed, http.StatusInternalServerError},
	} {
		n.mu.Lock()
		n.fail = &rpc.Error{Code: string(ec.rpcCode), Message: "detail"}
		n.mu.Unlock()
		code, out := clipCall(t, mux, "PUT", "/api/v1/machines/box/work-dir", `{"path":"/mnt/work"}`, "full")
		if code != ec.status || out["code"] != string(ec.rpcCode) {
			t.Errorf("rpc code %q: got %d %v, want %d %q", ec.rpcCode, code, out, ec.status, ec.rpcCode)
		}
	}
}

func TestWorkDirReadOnlyDeviceMethodAllowlist(t *testing.T) {
	if !isReadOnlyDeviceMethod(proto.MethodMachineWorkDirGet) {
		t.Fatal("machine.work_dir.get must be in isReadOnlyDeviceMethod")
	}
	if isReadOnlyDeviceMethod(proto.MethodMachineWorkDirSet) {
		t.Fatal("machine.work_dir.set must NOT be in isReadOnlyDeviceMethod")
	}
}
