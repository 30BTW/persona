package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// NodeUpdateDeps binds POST /api/v1/machines/{mid}/node-update/{action} to the hub's machine
// roster and node relay. The root keeps machine resolution, the manager-caller marker and the
// node RPC with its error mapping; this package owns registration, the full-credential gate,
// request parsing and validation, the typed request record and the HTTP response mapping.
type NodeUpdateDeps = nodeUpdateDeps

type nodeUpdateDeps struct {
	// FullCredentials reports whether the request principal is a full device (roleFull).
	FullCredentials func(r *http.Request) bool
	// MachineCall resolves mid and binds managerID as the manager caller on the node RPC. It
	// returns ok=false for an unknown machine; the handler answers that case itself.
	MachineCall func(mid, managerID string) (NodeUpdateCall, bool)
	// MachineOwner is the manager carrying mid; only that manager may relay node updates.
	MachineOwner func(mid string) string
	// CallError maps a node RPC failure through the hub's manager-offline and API error mapping.
	CallError func(w http.ResponseWriter, r *http.Request, err error)
}

// NodeUpdateCall is one resolved machine's node RPC. The root applies the manager caller marker
// when invoking it; params are the raw JSON object the node receives.
type NodeUpdateCall = nodeUpdateCall

type nodeUpdateCall func(ctx context.Context, method string, params any, out any) error

// nodeUpdateRelayRequest is the JSON body the node-update relay accepts.
type nodeUpdateRelayRequest struct {
	ManagerID  string          `json:"manager_id"`
	MachineUID string          `json:"machine_uid"`
	Executable string          `json:"executable"`
	OS         string          `json:"os"`
	Arch       string          `json:"arch"`
	Params     json.RawMessage `json:"params"`
}

// RegisterNodeUpdateRoutes mounts the transactional node-update relay on the protected app api
// mux at the same call point as the root's old nodeUpdateRelayRoutes registrar.
func RegisterNodeUpdateRoutes(api *http.ServeMux, deps NodeUpdateDeps) {
	api.HandleFunc("POST /api/v1/machines/{mid}/node-update/{action}", func(w http.ResponseWriter, r *http.Request) {
		NodeUpdateRelay(w, r, deps)
	})
}

// NodeUpdateRelay validates the request and relays the fixed node.update methods to the machine's
// resident node. A publisher can use the existing devices.call relay without requiring a new
// package selector in the manager that carries the node; no installation logic or arbitrary node
// method is exposed here. It is exported so the root can keep its white-box method seam.
func NodeUpdateRelay(w http.ResponseWriter, r *http.Request, deps NodeUpdateDeps) {
	if !deps.FullCredentials(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("node updates need full credentials"))
		return
	}
	methods := map[string]string{"info": "node.info", "sessions": "sessions.list", "begin": "node.update.begin",
		"chunk": "node.update.chunk", "commit": "node.update.commit", "abort": "node.update.abort", "confirm": "node.update.confirm"}
	method, ok := methods[r.PathValue("action")]
	if !ok {
		apierr.Write(w, http.StatusNotFound, errors.New("unknown node update action"))
		return
	}
	var p nodeUpdateRelayRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		apierr.Write(w, http.StatusBadRequest, errors.New("expected one request object"))
		return
	}
	if p.ManagerID == "" || p.MachineUID == "" || p.OS == "" || p.Arch == "" || !NodeExecutableAbs(p.OS, p.Executable) {
		apierr.Write(w, http.StatusBadRequest, errors.New("explicit manager, machine UID, executable and platform are required"))
		return
	}
	mid := r.PathValue("mid")
	call, ok := deps.MachineCall(mid, p.ManagerID)
	if !ok {
		apierr.Write(w, http.StatusNotFound, errors.New("unknown machine"))
		return
	}
	if deps.MachineOwner(mid) != p.ManagerID {
		apierr.Write(w, http.StatusConflict, errors.New("machine owner changed"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), NodeUpdateRelayLimit(method))
	defer cancel()
	var info proto.NodeInfo
	// An empty object is the node.info parameter set; json.RawMessage marshals to the same {}
	// bytes as the previous empty map without introducing a weak map type here.
	if err := call(ctx, "node.info", json.RawMessage(`{}`), &info); err != nil {
		deps.CallError(w, r, err)
		return
	}
	if info.MachineUID != p.MachineUID || info.Executable != p.Executable || info.OS != p.OS || info.Arch != p.Arch || deps.MachineOwner(mid) != p.ManagerID {
		apierr.Write(w, http.StatusConflict, errors.New("node identity changed"))
		return
	}
	if !info.NodeUpdate || !slices.Contains(info.Capabilities, nodeproto.NodeUpdate) {
		apierr.Write(w, http.StatusConflict, errors.New("resident node does not support transactional updates"))
		return
	}
	if method == "node.info" {
		apierr.WriteJSON(w, info)
		return
	}
	params := p.Params
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(params)), "{") || !json.Valid(params) {
		apierr.Write(w, http.StatusBadRequest, errors.New("params must be an object"))
		return
	}
	if method == "sessions.list" && string(params) != "{}" {
		apierr.Write(w, http.StatusBadRequest, errors.New("sessions takes no parameters"))
		return
	}
	var out json.RawMessage
	if err := call(ctx, method, params, &out); err != nil {
		deps.CallError(w, r, err)
		return
	}
	apierr.WriteJSON(w, out)
}

// nodeUpdateCommitLimit bounds a relayed node.update.commit: nodeupdate.CommitWait (6 min 10 s) and 10 s more. The
// hub's program does not link the node's update code (depguard), so TestNodeUpdateRelayWaitsForCommit holds this
// above CommitWait instead.
const nodeUpdateCommitLimit = 6*time.Minute + 20*time.Second

// NodeUpdateRelayLimit bounds one relayed call. The node answers node.update.commit once the upload passed its
// self-checks, which a scan of a new file can hold for a minute each (nodeupdate.CommitWait): cut off sooner, the
// manager takes a slow answer for a lost one.
func NodeUpdateRelayLimit(method string) time.Duration {
	if method == "node.update.commit" {
		return nodeUpdateCommitLimit
	}
	return 45 * time.Second
}

// NodeExecutableAbs checks whether executable is an absolute path in the target node's OS syntax
// rather than the hub host's OS syntax.
func NodeExecutableAbs(targetOS, executable string) bool {
	if targetOS == "windows" {
		return proto.WindowsPath(executable)
	}
	return path.IsAbs(executable)
}
