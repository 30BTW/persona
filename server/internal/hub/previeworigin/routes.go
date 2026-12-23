package previeworigin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/preview"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

const (
	// previewOpenWait covers starting the browser on the computer (a second or two, more on a slow disk).
	previewOpenWait = 40 * time.Second
	// previewReadLimit: what the web sends is input and short commands.
	previewReadLimit = 1 << 20
)

// NodeInfo is the node handshake facts previewable inspects.
type NodeInfo = nodeInfo

type nodeInfo struct {
	Protocol     int
	Version      string
	Capabilities []string
}

// Machine is the root's machine adapter for one request. ConfigName is the configured name used in refusals; Name is
// the display name attached to relayed node errors. The functions are bound to that machine.
type Machine = machine

type machine struct {
	ConfigName  string
	Name        func() string
	Info        func() NodeInfo
	PortAllowed func(port int) bool
	PortStreams func() *streams.Mux
	Call        func(ctx context.Context, method string, params any, out any) error
}

// Deps binds the preview routes to the hub root's machine resolution, relay tracking and stream ids.
type Deps = deps

type deps struct {
	// WithMachine resolves {mid}, answers the unknown-machine error and attaches the machine to error bodies.
	WithMachine func(next func(http.ResponseWriter, *http.Request, Machine)) http.HandlerFunc
	// Grant serves POST …/preview/grant; its state and one-time codes stay in the root preview-origin handler.
	Grant http.HandlerFunc
	// Full reports whether the request's credential may start servers and open previews.
	Full func(r *http.Request) bool
	// TrackRelayed keeps a relayed request under its credential until untrack is called.
	TrackRelayed func(r *http.Request) (*http.Request, func())
	// CallErr maps a node/RPC failure to the same response as every other relayed hub call.
	CallErr func(w http.ResponseWriter, r *http.Request, err error)
	// StreamID mints an id in the root's hub-wide stream sequence.
	StreamID func() string
	// MaxStreams is the per-machine stream ceiling.
	MaxStreams int
}

// StartRequest is POST …/preview/start's body.
type StartRequest = startRequest

type startRequest struct {
	Cwd       string `json:"cwd"`
	Name      string `json:"name"`
	Workspace string `json:"workspace"`
	Kind      string `json:"kind"`
}

// RegisterRoutes mounts the dev-server preview API on the app API mux. The isolated preview-origin Host handler is
// separate; these are the signed-in machine routes.
func RegisterRoutes(api *http.ServeMux, deps Deps) {
	api.HandleFunc("GET /api/v1/machines/{mid}/preview/servers", deps.WithMachine(previewServers(deps)))
	api.HandleFunc("POST /api/v1/machines/{mid}/preview/start", deps.WithMachine(previewStart(deps)))
	api.HandleFunc("GET /api/v1/machines/{mid}/preview/connect", deps.WithMachine(previewConnect(deps)))
	api.HandleFunc("POST /api/v1/machines/{mid}/preview/grant", deps.Grant)
}

// previewable refuses (and says so) a machine whose node has no previews: one from before them.
func previewable(w http.ResponseWriter, m Machine) bool {
	info := m.Info()
	if slices.Contains(info.Capabilities, nodeproto.Preview) || (info.Protocol == 0 && info.Version == "") { // "": a test's or a dev node
		return true
	}
	apierr.WriteCode(w, http.StatusConflict, proto.CodeNodeOutdated,
		fmt.Errorf("%s: update Persona on this computer to preview its dev servers", m.ConfigName))
	return false
}

// previewServers is GET …/preview/servers?cwd=: the dev servers of a session's folder (its .claude/launch.json).
func previewServers(deps Deps) func(http.ResponseWriter, *http.Request, Machine) {
	return func(w http.ResponseWriter, r *http.Request, m Machine) {
		cwd := r.URL.Query().Get("cwd")
		if cwd == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("cwd is required"))
			return
		}
		if !previewable(w, m) {
			return
		}
		out, ok := callNode(w, r, m, deps, "preview.servers", map[string]any{"cwd": cwd}, 15*time.Second)
		if !ok {
			return
		}
		writeRawJSON(w, out)
	}
}

// previewStart is POST …/preview/start {cwd, name, workspace, kind}: run a launch.json entry in a new terminal tab of
// the workspace. The user saw its command and confirmed it in the panel.
func previewStart(deps Deps) func(http.ResponseWriter, *http.Request, Machine) {
	return func(w http.ResponseWriter, r *http.Request, m Machine) {
		if !deps.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("this device cannot start servers"))
			return
		}
		var body StartRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeBodyErr(w, err, errors.New("cwd, name and workspace are required"))
			return
		}
		if body.Cwd == "" || body.Name == "" || body.Workspace == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("cwd, name and workspace are required"))
			return
		}
		if !previewable(w, m) {
			return
		}
		out, ok := callNode(w, r, m, deps, "preview.start", body, 30*time.Second)
		if !ok {
			return
		}
		writeRawJSON(w, out)
	}
}

// previewConnect is GET …/preview/connect?port=&path=&w=&h=&dpr=&mobile=: a WebSocket to a preview of the port.
// Refused before the upgrade: 403 (a device that cannot, a port not allowed), 409 node_outdated, 503 (offline), 429.
// After it, when the node cannot open the preview: an error message {t: "error", code, error} and the close (codes
// port_gone, no_browser, browser_failed, offline, failed).
func previewConnect(deps Deps) func(http.ResponseWriter, *http.Request, Machine) {
	return func(w http.ResponseWriter, r *http.Request, m Machine) {
		q := r.URL.Query()
		port, err := strconv.Atoi(q.Get("port"))
		if err != nil || port <= 0 || port > 65535 {
			apierr.Write(w, http.StatusBadRequest, errors.New("bad port"))
			return
		}
		if !deps.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("this device cannot open previews"))
			return
		}
		if !m.PortAllowed(port) {
			apierr.Write(w, http.StatusForbidden, fmt.Errorf("port %d is not an agent's and was not opened", port))
			return
		}
		if !previewable(w, m) {
			return
		}
		mux := m.PortStreams()
		if mux == nil {
			apierr.Write(w, http.StatusServiceUnavailable, fmt.Errorf("%s: %w", m.ConfigName, apierr.ErrOffline))
			return
		}
		if mux.Len() >= deps.MaxStreams {
			apierr.Write(w, http.StatusTooManyRequests, errors.New("too many connections to this machine"))
			return
		}
		// Use the pre-trackRelayed request for the client-close decision so a revoked relay child context is not read as
		// a 499 client disconnect (#19729 review r4).
		clientReq := r
		r, untrack := deps.TrackRelayed(r)
		defer untrack()
		if err := r.Context().Err(); err != nil {
			deps.CallErr(w, clientReq, err)
			return
		}
		num := func(k string) float64 { f, _ := strconv.ParseFloat(q.Get(k), 64); return f }
		// Upgraded before the node is asked: a browser cannot read why a WebSocket was refused, and opening can fail
		// for reasons the panel has to say (no browser on that computer, the server stopped). Those come as an error
		// message, then the close.
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		stopClose := context.AfterFunc(r.Context(), func() { _ = c.CloseNow() })
		defer stopClose()
		id := deps.StreamID()
		if err := mux.Open(id); err != nil {
			previewRefuse(r.Context(), c, "offline", err)
			return
		}
		octx, cancel := context.WithTimeout(r.Context(), previewOpenWait)
		var opened struct {
			Browser string `json:"browser"`
		}
		err = m.Call(octx, proto.MethodPreviewOpen, map[string]any{
			"id": id, "port": port, "path": q.Get("path"), "w": int(num("w")), "h": int(num("h")), "dpr": num("dpr"), "mobile": q.Get("mobile") == "1",
		}, &opened)
		cancel()
		if err != nil {
			mux.Abort(id, err)
			code := "failed"
			var re *rpc.Error
			if errors.As(err, &re) && re.Code != "" {
				code = re.Code
			} else if errors.Is(err, apierr.ErrOffline) {
				code = "offline"
			}
			previewRefuse(r.Context(), c, code, err)
			return
		}
		c.SetReadLimit(previewReadLimit)
		mine, theirs := net.Pipe()
		mux.Start(id, theirs)
		ctx, done := context.WithCancel(r.Context())
		defer done()
		defer mine.Close()
		go func() { // the web's messages, framed for the node
			defer done()
			for {
				typ, b, err := c.Read(ctx)
				if err != nil {
					return
				}
				kind := preview.Text
				if typ == websocket.MessageBinary {
					kind = preview.Binary
				}
				if preview.WriteFrame(mine, kind, b) != nil {
					return
				}
			}
		}()
		go func() { // the node's frames, as messages
			defer done()
			br := bufio.NewReaderSize(mine, 64<<10)
			for {
				kind, b, err := preview.ReadFrame(br)
				if err != nil {
					return
				}
				typ := websocket.MessageText
				if kind == preview.Binary {
					typ = websocket.MessageBinary
				}
				if c.Write(ctx, typ, b) != nil {
					return
				}
			}
		}()
		<-ctx.Done()
		if err := r.Context().Err(); err != nil {
			_ = c.CloseNow()
			mux.Abort(id, err)
			return
		}
		_ = c.Close(websocket.StatusNormalClosure, "")
	}
}

// callNode relays one preview request to the node with the caller's timeout and the root's error mapping.
func callNode(w http.ResponseWriter, r *http.Request, m Machine, deps Deps, method string, params any, timeout time.Duration) (json.RawMessage, bool) {
	w = apierr.WithMachine(w, m.Name())
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	var out json.RawMessage
	if err := m.Call(ctx, method, params, &out); err != nil {
		deps.CallErr(w, r, err)
		return nil, false
	}
	return out, true
}

func writeRawJSON(w http.ResponseWriter, out json.RawMessage) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(out)
}

func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

// previewRefuse tells the web why its preview did not open, and closes.
func previewRefuse(ctx context.Context, c *websocket.Conn, code string, err error) {
	b, _ := json.Marshal(map[string]any{"t": "error", "code": code, "error": err.Error()})
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = c.Write(wctx, websocket.MessageText, b)
	_ = c.Close(websocket.StatusNormalClosure, code)
}
