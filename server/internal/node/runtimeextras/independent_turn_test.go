package runtimeextras

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIndependentTurnNormalization(t *testing.T) {
	a := proto.Session{SessionID: "external", Status: proto.StatusWorking, SourceKind: proto.SourceRuntime, SourceInstanceID: "observer", Capabilities: &proto.SessionCapabilities{IndependentTurn: true}}
	b := a
	b.SessionID = "second"
	b.Capabilities = nil
	for _, tc := range []struct {
		name      string
		eligible  bool
		duplicate bool
		owned     bool
		want      bool
	}{
		{"observed", true, false, false, true},
		{"no native probe", false, false, false, false},
		{"duplicate id", true, true, false, false},
		{"managed", true, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []proto.Session{a, b}
			if tc.duplicate {
				raw[1].SessionID = a.SessionID
			}
			observed := IndependentTurns(raw, tc.eligible)
			// Normalized rows with identical capabilities share a pointer.
			shared := &proto.SessionCapabilities{}
			raw[0].Capabilities, raw[1].Capabilities = shared, shared
			raw[0].StartedByPersona = tc.owned
			observed.Apply(&raw)
			if proto.IndependentRuntimeTurn(raw[0]) != tc.want || proto.IndependentRuntimeTurn(raw[1]) || shared.IndependentTurn {
				t.Fatal("unexpected evidence after normalization")
			}
		})
	}
}
func TestIndependentTurnRequiresLiveProbe(t *testing.T) {
	if ProbeIdle(t.Context(), nil) {
		t.Fatal("no authority")
	}
}
