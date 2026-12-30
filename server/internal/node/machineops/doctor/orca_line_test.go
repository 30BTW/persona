package doctor_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/proto"
)

// node doctor's orca line: running (ok, with its version), installed and stopped or incompatible (warnings that say
// what to do), and no line at all on a machine without Orca.
func TestDoctorOrcaLine(t *testing.T) {
	for _, tc := range []struct {
		e      proto.Engine
		status string
		key    string
	}{
		{proto.Engine{ID: "orca", Available: true, Version: "1.4.277", State: proto.EngineRunning}, doctor.DoctorOK, "node-doctor.orca_ok"},
		{proto.Engine{ID: "orca", State: proto.EngineStopped}, doctor.DoctorWarn, "node-doctor.orca_stopped"},
		{proto.Engine{ID: "orca", Version: "1.4.100", State: proto.EngineIncompatible}, doctor.DoctorWarn, "node-doctor.orca_incompatible"},
		{proto.Engine{ID: "orca", State: proto.EngineMissing}, "", ""},
		{proto.Engine{ID: "orca"}, "", ""}, // a state this build does not know
	} {
		c, ok := doctor.CheckOrcaIn(context.Background(), func(context.Context) proto.Engine { return tc.e }, i18n.En)
		if tc.key == "" {
			if ok {
				t.Errorf("%+v: a line %+v for a machine without Orca", tc.e, c)
			}
			continue
		}
		want := i18n.T(i18n.En, tc.key, i18n.Args{"version": tc.e.Version})
		if !ok || c.Name != "orca" || c.Status != tc.status || c.Detail != want || tc.status == doctor.DoctorWarn && c.Hint == "" {
			t.Errorf("%+v: %+v, want %s %q", tc.e, c, tc.status, want)
		}
	}
}
