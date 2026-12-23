package httpauth

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// DevicePrefsHost binds the HTTP handlers to the hub's live device-preference relay.
type DevicePrefsHost interface {
	IsFull(*http.Request) bool
	Targets() assistantwire.DevicePrefTargets
	Relay(context.Context, json.RawMessage) (assistantwire.DevicePrefReply, error)
	Logf(string, ...any)
}

type devicePrefsListResponse struct {
	Settings []devicewire.DevicePrefOption    `json:"settings"`
	Targets  []assistantwire.DevicePrefTarget `json:"targets"`
}

type devicePrefsCommandRequest struct {
	Action string                        `json:"action"`
	Target devicewire.DevicePrefTargetID `json:"target"`
	Key    devicewire.DevicePrefKey      `json:"key"`
	Value  devicewire.DevicePrefValue    `json:"value,omitempty"`
	Before devicewire.DevicePrefValue    `json:"before,omitempty"`
}

// RegisterDevicePrefRoutes mounts GET and POST /api/v1/settings/device-prefs. Both routes require a full owner
// credential (the hub's full auth middleware + explicit IsFull check) and never accept scoped, read-only, answer, or
// extension tokens.
func RegisterDevicePrefRoutes(mux *http.ServeMux, host DevicePrefsHost) {
	mux.HandleFunc("GET /api/v1/settings/device-prefs", func(w http.ResponseWriter, r *http.Request) {
		if host == nil || !host.IsFull(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("full owner access is required"))
			return
		}
		query := r.URL.Query().Get("query")
		targets := host.Targets()
		if targets.Targets == nil {
			targets.Targets = []assistantwire.DevicePrefTarget{}
		}
		apierr.WriteJSON(w, devicePrefsListResponse{
			Settings: devicewire.FilterDevicePrefOptions(query),
			Targets:  targets.Targets,
		})
	})

	mux.HandleFunc("POST /api/v1/settings/device-prefs", func(w http.ResponseWriter, r *http.Request) {
		if host == nil || !host.IsFull(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("full owner access is required"))
			return
		}
		var req devicePrefsCommandRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("invalid device preference request"))
			return
		}
		var extra struct{}
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			apierr.Write(w, http.StatusBadRequest, errors.New("unexpected trailing JSON data"))
			return
		}
		if len(req.Target) != 24 {
			apierr.Write(w, http.StatusBadRequest, errors.New("invalid target id"))
			return
		}
		if _, err := hex.DecodeString(string(req.Target)); err != nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("invalid target id"))
			return
		}
		opt, ok := devicewire.LookupDevicePrefOption(req.Key)
		if !ok {
			apierr.Write(w, http.StatusBadRequest, errors.New("unknown device preference key"))
			return
		}
		switch req.Action {
		case "get":
			if req.Value != "" || req.Before != "" {
				apierr.Write(w, http.StatusBadRequest, errors.New("get does not take value or before"))
				return
			}
			reply, err := relayDevicePrefCall(r.Context(), host, assistantwire.DevicePrefCall{
				Target: req.Target,
				Query:  devicewire.DevicePrefQuery{Key: req.Key},
			})
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, err)
				return
			}
			apierr.WriteJSON(w, reply)
		case "set", "reset":
			if opt.Gesture {
				apierr.WriteJSON(w, assistantwire.DevicePrefReply{
					DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusUserGestureRequired},
				})
				return
			}
			if opt.Protected {
				apierr.WriteCode(w, http.StatusForbidden, "protected_setting", errors.New("protected safety setting cannot be changed over this endpoint"))
				return
			}
			if req.Before == "" || !slices.Contains(opt.Values, req.Before) {
				apierr.Write(w, http.StatusBadRequest, errors.New("valid before value is required for set or reset"))
				return
			}
			desired := req.Value
			if req.Action == "set" {
				if desired == "" || !slices.Contains(opt.Values, desired) {
					apierr.Write(w, http.StatusBadRequest, errors.New("invalid value for device preference"))
					return
				}
			} else {
				if desired == "" {
					cur, err := relayDevicePrefCall(r.Context(), host, assistantwire.DevicePrefCall{
						Target: req.Target,
						Query:  devicewire.DevicePrefQuery{Key: req.Key},
					})
					if err != nil {
						apierr.Write(w, http.StatusServiceUnavailable, err)
						return
					}
					if cur.Status != devicewire.DevicePrefStatusOk || !slices.Contains(opt.Values, cur.Default) {
						apierr.WriteJSON(w, cur)
						return
					}
					desired = cur.Default
				} else if !slices.Contains(opt.Values, desired) {
					apierr.Write(w, http.StatusBadRequest, errors.New("invalid reset value for device preference"))
					return
				}
			}
			reply, err := relayDevicePrefCall(r.Context(), host, assistantwire.DevicePrefCall{
				Target: req.Target,
				Query: devicewire.DevicePrefQuery{
					Key:    req.Key,
					Change: &devicewire.DevicePrefChange{Before: req.Before, After: desired},
				},
			})
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, err)
				return
			}
			host.Logf("device-prefs http %s key=%s target=%s before=%s after=%s status=%s", req.Action, req.Key, req.Target, req.Before, desired, reply.Status)
			apierr.WriteJSON(w, reply)
		default:
			apierr.Write(w, http.StatusBadRequest, errors.New("action must be get, set, or reset"))
		}
	})
}

func relayDevicePrefCall(ctx context.Context, host DevicePrefsHost, call assistantwire.DevicePrefCall) (assistantwire.DevicePrefReply, error) {
	if host == nil {
		return assistantwire.DevicePrefReply{DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOffline}}, nil
	}
	raw, err := json.Marshal(call)
	if err != nil {
		return assistantwire.DevicePrefReply{}, err
	}
	return host.Relay(ctx, raw)
}
