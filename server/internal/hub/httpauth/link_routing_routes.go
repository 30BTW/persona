package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/linkwire"
	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Cross-machine link routing: browser discovery and native URL open on one machine. These routes are answered by the
// hub itself (not relayed to a manager) and call the node over the machine's RPC peer. Only the user's own full
// device credential may use them; pairing, extension, read-only and scoped credentials are refused by OwnDevice.

// LinkMachine is the hub adapter for one resolved machine.
type LinkMachine interface {
	Call(ctx context.Context, method string, params any, out any) error
	Announces(capability string) bool
}

// LinkRouting binds the routes to the hub root. The hub supplies an unexported implementation; the interface keeps
// the httpauth package free of exported data records.
type LinkRouting interface {
	// WithMachine resolves {mid} and hands the handler the machine adapter.
	WithMachine(fn func(http.ResponseWriter, *http.Request, LinkMachine)) http.HandlerFunc
	// OwnDevice reports whether the caller is one of the owner's own signed-in full devices.
	OwnDevice(r *http.Request) bool
	// OpenAllowed is the per-device/machine rate limit for POST .../open-url.
	OpenAllowed(r *http.Request, machineID string) bool
	// Audit records a security-sensitive open attempt. detail must contain host-only fields; the handler never puts a
	// full URL (query/fragment/userinfo) into it.
	Audit(r *http.Request, machineID, action string, detail map[string]any)
	// CallErr maps a node/RPC failure to the shared error body (including offline and manager-offline).
	CallErr(w http.ResponseWriter, r *http.Request, err error)
}

// RegisterLinkRoutingRoutes mounts the two machine routes on the protected app API mux.
func RegisterLinkRoutingRoutes(mux *http.ServeMux, d LinkRouting) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/browsers", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m LinkMachine) {
		linkBrowsers(w, r, d, m)
	}))
	mux.HandleFunc("POST /api/v1/machines/{mid}/open-url", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m LinkMachine) {
		linkOpenURL(w, r, d, m)
	}))
}

func linkBrowsers(w http.ResponseWriter, r *http.Request, d LinkRouting, m LinkMachine) {
	if !d.OwnDevice(r) {
		writeErrCode(w, http.StatusForbidden, "forbidden", errors.New("only your own signed-in devices can list this machine's browsers"))
		return
	}
	if !m.Announces(nodeproto.OpenURL) {
		writeErrCode(w, http.StatusConflict, "node_outdated", errors.New("this computer's Persona node is too old to open links on another machine; update it"))
		return
	}
	var out linkwire.BrowsersListReply
	if err := m.Call(r.Context(), nodeproto.MethodBrowsersList, struct{}{}, &out); err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, out)
}

func linkOpenURL(w http.ResponseWriter, r *http.Request, d LinkRouting, m LinkMachine) {
	machineID := r.PathValue("mid")
	if !d.OwnDevice(r) {
		writeErrCode(w, http.StatusForbidden, "forbidden", errors.New("only your own signed-in devices can open URLs on another machine"))
		return
	}
	if !d.OpenAllowed(r, machineID) {
		writeErrCode(w, http.StatusTooManyRequests, "rate_limited", errors.New("too many open requests for this machine; wait a moment and try again"))
		return
	}

	var in linkwire.OpenURLRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	if err := dec.Decode(&in); err != nil {
		writeErrCode(w, http.StatusBadRequest, "link_url_invalid", errors.New("bad request body"))
		return
	}

	// Validate at the hub before the RPC so the policy is enforced even if the node is older or misbehaves. The node
	// validates again. Audit only the host, never the path/query/fragment.
	decURL, err := netaddr.Validate(in.URL, in.AllowPrivateNetwork)
	auditDetail := map[string]any{}
	if err == nil {
		auditDetail = decURL.AuditHost()
	} else {
		auditDetail["reason"] = "invalid_url"
	}
	auditDetail["browser_id"] = in.BrowserID
	auditDetail["profile_id"] = in.ProfileID
	auditDetail["private_network"] = in.AllowPrivateNetwork

	if err != nil {
		action, status, code := linkURLHTTPError(err)
		auditDetail["outcome"] = action
		d.Audit(r, machineID, "open_url_blocked", auditDetail)
		writeErrCode(w, status, code, err)
		return
	}

	if !m.Announces(nodeproto.OpenURL) {
		d.Audit(r, machineID, "open_url_blocked", withOutcome(auditDetail, "node_outdated"))
		writeErrCode(w, http.StatusConflict, "node_outdated", errors.New("this computer's Persona node is too old to open links on another machine; update it"))
		return
	}

	var out linkwire.OpenURLReply
	if err := m.Call(r.Context(), nodeproto.MethodOpenURL, in, &out); err != nil {
		detail := withOutcome(auditDetail, "error")
		if code := nodeCode(err); code != "" {
			detail["node_code"] = code
		}
		d.Audit(r, machineID, "open_url_failed", detail)
		writeNodeOpenError(w, r, d, err)
		return
	}

	d.Audit(r, machineID, "open_url", withOutcome(auditDetail, "opened"))
	writeJSON(w, out)
}

func withOutcome(detail map[string]any, outcome string) map[string]any {
	detail["outcome"] = outcome
	return detail
}

func linkURLHTTPError(err error) (action string, status int, code string) {
	switch {
	case errors.Is(err, netaddr.ErrMetadataBlocked):
		return "metadata_blocked", http.StatusForbidden, "link_metadata_blocked"
	case errors.Is(err, netaddr.ErrPrivateBlocked):
		return "private_blocked", http.StatusForbidden, "link_private_network_blocked"
	default:
		return "invalid_url", http.StatusBadRequest, "link_url_invalid"
	}
}

func nodeCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// writeNodeOpenError maps the node's stable refusal codes to HTTP statuses; anything else goes through the hub's
// shared RPC error mapper (offline, outdated, timeout…).
func writeNodeOpenError(w http.ResponseWriter, r *http.Request, d LinkRouting, err error) {
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case nodeproto.CodeLinkRequestInvalid, nodeproto.CodeLinkURLInvalid:
			writeErrCode(w, http.StatusBadRequest, re.Code, err)
			return
		case nodeproto.CodeLinkMetadataBlocked, nodeproto.CodeLinkPrivateNetwork:
			writeErrCode(w, http.StatusForbidden, re.Code, err)
			return
		case nodeproto.CodeBrowserUnknown:
			writeErrCode(w, http.StatusNotFound, re.Code, err)
			return
		case nodeproto.CodeBrowserUnavailable, nodeproto.CodeBrowserLaunchFailed:
			writeErrCode(w, http.StatusServiceUnavailable, re.Code, err)
			return
		}
	}
	d.CallErr(w, r, err)
}
