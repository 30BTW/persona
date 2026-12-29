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

// #47641: runtime rows (e.g. T3 Code, OpenCode) must never inherit RestartGone.
func TestNormalizeRuntimeRowsStripsRestartGone(t *testing.T) {
	for _, rt := range []string{"t3code", "opencode"} {
		forged := proto.Session{SessionID: "rt-1", Status: proto.StatusInterrupted, SourceKind: proto.SourceRuntime}
		forged.SetRestartGone(true)
		got := NormalizeRuntimeRows(
			[]proto.Session{forged}, map[string]string{}, nil,
			rt, rt, rt, "", "cursor", "paseo", "@",
			false, false, false, "readonly",
			true, true, false, false, false, false, false, false, false, false, false, false, false, false,
			nil, func(string) bool { return true }, func(string) bool { return false },
			func(string) (string, bool) { return "", false }, func(string, string) string { return "" },
			func(_, s string) string { return s }, func(s string) string { return s },
			8, 8, 8, func(string) bool { return false }, func(string, proto.StopCause) {}, func(string) {},
		)
		if len(got) != 1 || got[0].RestartGone() {
			t.Fatalf("%s: NormalizeRuntimeRows kept RestartGone: %+v", rt, got)
		}
	}
}
