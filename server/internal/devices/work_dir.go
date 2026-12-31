package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	workDirBodyLimit   = 4 << 10
	workDirCallTimeout = 10 * time.Second
)

func (d *Devices) workDirRoutes(route func(string, func(http.ResponseWriter, *http.Request, *Machine))) {
	route(devicewire.MachineWorkDirGetRoute, d.getMachineWorkDir)
	route(devicewire.MachineWorkDirPutRoute, d.putMachineWorkDir)
}

func (d *Devices) getMachineWorkDir(w http.ResponseWriter, r *http.Request, m *Machine) {
	if !machineReadReady(w, m, nodeproto.WorkDirSetting, "devices-api.work_dir_deadline", "devices-api.work_dir_offline", "devices-api.work_dir_node_outdated") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), workDirCallTimeout)
	defer cancel()
	var out proto.MachineWorkDirState
	if err := m.call(ctx, proto.MethodMachineWorkDirGet, struct{}{}, &out); err != nil {
		d.writeWorkDirErr(w, m, "get", err)
		return
	}
	writeJSON(w, out)
}

func (d *Devices) putMachineWorkDir(w http.ResponseWriter, r *http.Request, m *Machine) {
	if !fullRole(r) {
		writeErrCode(w, http.StatusForbidden, proto.CodeReadOnly, i18n.Err("devices-api.work_dir_read_only"))
		return
	}
	var in struct {
		Path *string `json:"path"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, workDirBodyLimit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Path == nil {
		writeErrCode(w, http.StatusBadRequest, codeBadRequest, i18n.Err("devices-api.work_dir_bad_request"))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeErrCode(w, http.StatusBadRequest, codeBadRequest, i18n.Err("devices-api.work_dir_bad_request"))
		return
	}
	if !machineReadReady(w, m, nodeproto.WorkDirSetting, "devices-api.work_dir_deadline", "devices-api.work_dir_offline", "devices-api.work_dir_node_outdated") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), workDirCallTimeout)
	defer cancel()
	var out proto.MachineWorkDirState
	if err := m.call(ctx, proto.MethodMachineWorkDirSet, proto.MachineWorkDirSetParams{Path: *in.Path}, &out); err != nil {
		d.writeWorkDirErr(w, m, "set", err)
		return
	}
	writeJSON(w, out)
}

func (d *Devices) writeWorkDirErr(w http.ResponseWriter, m *Machine, op string, err error) {
	var coded *rpc.Error
	errors.As(err, &coded)
	switch {
	case isOffline(err) && apierr.NodeCode(err) != "node_reconnecting":
		writeErrCode(w, http.StatusServiceUnavailable, devicewire.CodeMachineOffline, i18n.Err("devices-api.work_dir_offline", i18n.Args{"name": m.name()}))
	case coded != nil && (coded.Code == proto.CodeNodeOutdated || strings.HasPrefix(coded.Message, "unknown method")):
		writeErrCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("devices-api.work_dir_node_outdated"))
	case apierr.NodeCode(err) == "timeout":
		writeErrCode(w, http.StatusGatewayTimeout, devicewire.CodeDeadline, i18n.Err("devices-api.work_dir_deadline", i18n.Args{"name": m.name()}))
	case coded != nil:
		switch proto.WorkDirErrorCode(coded.Code) {
		case proto.WorkDirErrEnvOverride:
			writeErrCode(w, http.StatusConflict, string(proto.WorkDirErrEnvOverride), i18n.Err("devices-api.work_dir_env_override"))
		case proto.WorkDirErrUNCNotAllowed:
			writeErrCode(w, http.StatusBadRequest, string(proto.WorkDirErrUNCNotAllowed), i18n.Err("devices-api.work_dir_unc_not_allowed"))
		case proto.WorkDirErrInvalidPath:
			writeErrCode(w, http.StatusBadRequest, string(proto.WorkDirErrInvalidPath), i18n.Err("devices-api.work_dir_invalid_path"))
		case proto.WorkDirErrNotFound:
			writeErrCode(w, http.StatusBadRequest, string(proto.WorkDirErrNotFound), i18n.Err("devices-api.work_dir_not_found"))
		case proto.WorkDirErrNotDirectory:
			writeErrCode(w, http.StatusBadRequest, string(proto.WorkDirErrNotDirectory), i18n.Err("devices-api.work_dir_not_directory"))
		case proto.WorkDirErrNotEmpty:
			writeErrCode(w, http.StatusConflict, string(proto.WorkDirErrNotEmpty), i18n.Err("devices-api.work_dir_not_empty"))
		case proto.WorkDirErrInvalidConfig:
			writeErrCode(w, http.StatusInternalServerError, string(proto.WorkDirErrInvalidConfig), i18n.Err("devices-api.work_dir_invalid_config"))
		case proto.WorkDirErrWriteFailed:
			writeErrCode(w, http.StatusInternalServerError, string(proto.WorkDirErrWriteFailed), i18n.Err("devices-api.work_dir_write_failed"))
		default:
			d.logf("[%s] work-dir %s failed (%s)", m.cfg.ID, op, coded.Code)
			writeErrCode(w, http.StatusBadGateway, "work_dir_failed", i18n.Err("devices-api.work_dir_failed", i18n.Args{"name": m.name()}))
		}
	default:
		d.logf("[%s] work-dir %s failed", m.cfg.ID, op)
		writeErrCode(w, http.StatusBadGateway, "work_dir_failed", i18n.Err("devices-api.work_dir_failed", i18n.Args{"name": m.name()}))
	}
}
