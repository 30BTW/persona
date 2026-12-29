package relaypriority

import (
	"testing"

	"pgregory.net/rapid"
)

func TestEnforceMachineCallbackInterjectOwnerTapWithoutExplicitKey(t *testing.T) {
	t.Run("owner page tap gets legacy true when legacyOn=true and interject_background omitted", func(t *testing.T) {
		p := map[string]any{"resume_only": true}
		EnforceMachineCallbackInterject(p, true, true, true)
		if p["interject_background"] != true {
			t.Fatalf("owner page tap with legacyOn=true got interject_background=%v, want true", p["interject_background"])
		}
	})

	t.Run("owner page tap leaves interject_background unset when legacyOn=false", func(t *testing.T) {
		p := map[string]any{"resume_only": true}
		EnforceMachineCallbackInterject(p, false, true, true)
		if v, exists := p["interject_background"]; exists {
			t.Fatalf("owner page tap with legacyOn=false unexpectedly set interject_background=%v", v)
		}
	})

	t.Run("machine callback without explicit key still pins false under active owner turn", func(t *testing.T) {
		for _, marker := range []map[string]any{
			{"resume_only": true, "task_execution": true},
			{"resume_only": true, "message_source": "schedule"},
			{"resume_only": true, "a2a_interrupt": true},
		} {
			EnforceMachineCallbackInterject(marker, true, true, true)
			if marker["interject_background"] != false {
				t.Fatalf("machine callback %v got interject_background=%v, want false", marker, marker["interject_background"])
			}
		}
	})
}

func TestEnforceMachineCallbackInterjectProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		resumeOnly := rapid.Bool().Draw(rt, "resumeOnly")
		taskExec := rapid.Bool().Draw(rt, "taskExec")
		hasMsgSrc := rapid.Bool().Draw(rt, "hasMsgSrc")
		hasA2A := rapid.Bool().Draw(rt, "hasA2A")
		explicitMode := rapid.IntRange(0, 2).Draw(rt, "explicitMode") // 0: absent, 1: false, 2: true
		legacyOn := rapid.Bool().Draw(rt, "legacyOn")
		guardOn := rapid.Bool().Draw(rt, "guardOn")
		ownerTurnActive := rapid.Bool().Draw(rt, "ownerTurnActive")

		p := map[string]any{}
		if resumeOnly {
			p["resume_only"] = true
		}
		if taskExec {
			p["task_execution"] = true
		}
		if hasMsgSrc {
			p["message_source"] = "schedule"
		}
		if hasA2A {
			p["a2a_interrupt"] = true
		}
		if explicitMode == 1 {
			p["interject_background"] = false
		} else if explicitMode == 2 {
			p["interject_background"] = true
		}

		isMachine := MachineResumeCallback(p)
		EnforceMachineCallbackInterject(p, legacyOn, guardOn, ownerTurnActive)

		val, exists := p["interject_background"]
		if isMachine && guardOn && ownerTurnActive {
			if !exists || val != false {
				rt.Fatalf("guarded active machine callback must pin false, got (%v, %v)", val, exists)
			}
			return
		}
		switch explicitMode {
		case 1:
			if !exists || val != false {
				rt.Fatalf("explicit false must be preserved, got (%v, %v)", val, exists)
			}
		case 2:
			if !exists || val != true {
				rt.Fatalf("explicit true must be preserved, got (%v, %v)", val, exists)
			}
		case 0:
			if legacyOn {
				if !exists || val != true {
					rt.Fatalf("non-suppressed send with legacyOn=true must default to true (isMachine=%v), got (%v, %v)", isMachine, val, exists)
				}
			} else if exists {
				rt.Fatalf("non-suppressed send with legacyOn=false must leave key unset (isMachine=%v), got %v", isMachine, val)
			}
		}
	})
}
