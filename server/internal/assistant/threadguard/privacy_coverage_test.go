package threadguard

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestInteractionBlockedNotedSpaceExecutionCwdAndSessionMachineJustMe(t *testing.T) {
	isHealth := func(sp string) bool { return sp == identity.SpaceHealth }

	t.Run("noted health space blocks offline interaction session", func(t *testing.T) {
		p := fakePolicy{
			spaceBlocked: isHealth,
			notedSpaces: func(ids []string) (map[string]string, error) {
				out := map[string]string{}
				for _, id := range ids {
					if id == "sess_health_noted" {
						out[id] = identity.SpaceHealth
					}
				}
				return out, nil
			},
		}
		ix := proto.Interaction{MachineID: "mac", SessionID: "sess_health_noted", Cwd: "/home/u/work"}
		if !InteractionBlocked(ix, p) {
			t.Fatal("InteractionBlocked missed noted health space for interaction session")
		}
	})

	t.Run("noted space store error fails closed", func(t *testing.T) {
		p := fakePolicy{
			spaceBlocked: isHealth,
			notedSpaces: func([]string) (map[string]string, error) {
				return nil, errors.New("postgres timeout")
			},
		}
		ix := proto.Interaction{MachineID: "mac", SessionID: "sess_work", Cwd: "/home/u/work"}
		if !InteractionBlocked(ix, p) {
			t.Fatal("InteractionBlocked must fail closed when NotedSpaces returns an error")
		}
	})

	t.Run("just-me interaction with empty MachineID resolved via SessionMachine", func(t *testing.T) {
		p := fakePolicy{
			justMe: func(m, s string) bool { return m == "box" && s == "sess_jm" },
			sessionMach: func(s string) string {
				if s == "sess_jm" {
					return "box"
				}
				return ""
			},
		}
		ix := proto.Interaction{SessionID: "sess_jm", Cwd: "/home/u/work"}
		if !InteractionBlocked(ix, p) {
			t.Fatal("InteractionBlocked missed JustMe session resolved through SessionMachine")
		}
	})

	t.Run("execution cwd in health space blocks even when display cwd is redacted", func(t *testing.T) {
		p := fakePolicy{spaceBlocked: isHealth}
		ix := proto.Interaction{
			MachineID:    "mac",
			SessionID:    "sess_work",
			Cwd:          "repo",
			ExecutionCwd: "/home/u/.persona/health/records",
		}
		if !InteractionBlocked(ix, p) {
			t.Fatal("InteractionBlocked missed ExecutionCwd inside health space")
		}
	})
}

func TestTodoBlockedChecksOriginSupervisorSpacesAndAgentJustMeFallback(t *testing.T) {
	isHealth := func(sp string) bool { return sp == identity.SpaceHealth }

	t.Run("origin live session space blocked", func(t *testing.T) {
		p := fakePolicy{
			sessionSpace: func(_, s string) bool { return s == "origin_health" },
		}
		if !TodoBlocked(p, false, "origin_health", "", nil, "", "", "", "status update") {
			t.Fatal("TodoBlocked missed health space on origin session")
		}
	})

	t.Run("supervisor live session space blocked", func(t *testing.T) {
		p := fakePolicy{
			sessionSpace: func(_, s string) bool { return s == "sup_health" },
		}
		if !TodoBlocked(p, false, "", "sup_health", nil, "", "", "", "status update") {
			t.Fatal("TodoBlocked missed health space on supervisor session")
		}
	})

	t.Run("origin noted health space blocked", func(t *testing.T) {
		p := fakePolicy{
			spaceBlocked: isHealth,
			notedSpaces: func(ids []string) (map[string]string, error) {
				out := map[string]string{}
				for _, id := range ids {
					if id == "origin_noted_health" {
						out[id] = identity.SpaceHealth
					}
				}
				return out, nil
			},
		}
		if !TodoBlocked(p, false, "origin_noted_health", "", nil, "", "", "", "status update") {
			t.Fatal("TodoBlocked missed noted health space on origin session")
		}
	})

	t.Run("supervisor noted health space blocked", func(t *testing.T) {
		p := fakePolicy{
			spaceBlocked: isHealth,
			notedSpaces: func(ids []string) (map[string]string, error) {
				out := map[string]string{}
				for _, id := range ids {
					if id == "sup_noted_health" {
						out[id] = identity.SpaceHealth
					}
				}
				return out, nil
			},
		}
		if !TodoBlocked(p, false, "", "sup_noted_health", nil, "", "", "", "status update") {
			t.Fatal("TodoBlocked missed noted health space on supervisor session")
		}
	})

	t.Run("agent with empty machine resolved via SessionMachine or candidateMachines for JustMe", func(t *testing.T) {
		pCandidate := fakePolicy{
			justMe: func(m, s string) bool { return m == "mac" && s == "ag_jm" },
		}
		if !TodoBlocked(pCandidate, false, "", "", []Agent{NewAgent("", "ag_jm", "/home/u/work")}, "", "", "", "done", "mac") {
			t.Fatal("TodoBlocked missed JustMe agent with empty machine via candidateMachines")
		}
		pSessionMach := fakePolicy{
			justMe:      func(m, s string) bool { return m == "box" && s == "ag_jm2" },
			sessionMach: func(s string) string { return "box" },
		}
		if !TodoBlocked(pSessionMach, false, "", "", []Agent{NewAgent("", "ag_jm2", "/home/u/work")}, "", "", "", "done") {
			t.Fatal("TodoBlocked missed JustMe agent with empty machine via SessionMachine")
		}
	})
}

func TestRapidThreadGuardBlocksAnySensitiveSessionRole(t *testing.T) {
	if testing.Short() {
		t.Skip("property test skipped in -short mode")
	}
	rapid.Check(t, func(rt *rapid.T) {
		sensitiveSID := "sess_" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sid")
		role := rapid.IntRange(0, 3).Draw(rt, "role")       // 0=origin, 1=supervisor, 2=source, 3=agent
		mechanism := rapid.IntRange(0, 2).Draw(rt, "mech")  // 0=live space, 1=noted space, 2=justMe via SessionMachine
		machine := "mach_" + rapid.StringMatching(`[a-z0-9]{3,5}`).Draw(rt, "mach")

		var origin, sup, srcSess string
		var agents []Agent
		switch role {
		case 0:
			origin = sensitiveSID
		case 1:
			sup = sensitiveSID
		case 2:
			srcSess = sensitiveSID
		case 3:
			agents = []Agent{NewAgent("", sensitiveSID, "/home/u/work")}
		}

		p := fakePolicy{
			spaceBlocked: func(sp string) bool { return sp == identity.SpaceHealth },
			sessionMach: func(s string) string {
				if s == sensitiveSID {
					return machine
				}
				return ""
			},
		}
		switch mechanism {
		case 0:
			p.sessionSpace = func(_, s string) bool { return s == sensitiveSID }
		case 1:
			p.notedSpaces = func(ids []string) (map[string]string, error) {
				out := map[string]string{}
				for _, id := range ids {
					if id == sensitiveSID {
						out[id] = identity.SpaceHealth
					}
				}
				return out, nil
			}
		case 2:
			p.justMe = func(m, s string) bool { return m == machine && s == sensitiveSID }
		}

		if !TodoBlocked(p, false, origin, sup, agents, "", srcSess, "", "update") {
			rt.Fatalf("TodoBlocked failed to block role=%d mech=%d sid=%q", role, mechanism, sensitiveSID)
		}

		ix := proto.Interaction{SessionID: sensitiveSID, Cwd: "/home/u/work"}
		if !InteractionBlocked(ix, p) {
			rt.Fatalf("InteractionBlocked failed to block mech=%d sid=%q", mechanism, sensitiveSID)
		}
	})
}
