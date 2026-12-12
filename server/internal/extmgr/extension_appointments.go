package extmgr

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (ps *extensions) appointmentCall(ctx context.Context, run *extension.Extension, method string, params json.RawMessage) (json.RawMessage, error) {
	var scope string
	switch method {
	case assistantwire.MethodAppointmentsAvailability:
		scope = extension.ScopeAppointmentsRead
	case assistantwire.MethodAppointmentsBook, assistantwire.MethodAppointmentsCancel, assistantwire.MethodAppointmentsFinish:
		scope = extension.ScopeAppointmentsManage
	case assistantwire.MethodAppointmentsRing, assistantwire.MethodAppointmentsStatus:
		scope = extension.ScopeAppointmentsCall
	default:
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "unknown appointment operation"}
	}
	record := run.Record
	current := func() bool {
		live := ps.reg.SnapshotExact(record.ID)
		return sameExtensionRevision(live, run) && live.Record.StorageKey() == record.StorageKey() &&
			live.Record.Enabled && live.Problem == "" && slices.Contains(live.Record.Granted.Hub, scope)
	}
	if !record.UsesPublicRuntime() || record.InstalledAt.IsZero() || !slices.Contains(record.Granted.Hub, scope) || !current() {
		data, _ := json.Marshal(struct {
			Scope string `json:"scope"`
		}{scope})
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: method + ": requires " + scope, Data: data}
	}
	if ps.h == nil {
		return nil, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: errAssistantOffline.Error()}
	}
	owner := assistantwire.AppointmentInstallation{Extension: wireids.ExtensionID(record.ID), StorageID: wireids.ExtensionID(record.StorageKey()), InstalledAt: record.InstalledAt.UTC().Truncate(time.Microsecond)}
	var out json.RawMessage
	err := ps.h.kbAsk(assistantwire.WithAppointmentCaller(ctx, owner, current), method, params, &out)
	return out, err
}
