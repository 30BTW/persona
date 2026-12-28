package permconfirm_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestKiroRuntimePermissionConfirmationFollowsAdvertisedModes(t *testing.T) {
	listed := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass)
	for _, source := range []string{"kiro", proto.EnginePaseo} {
		kiro := models.StartAgent{Agent: "kiro", Snapshot: "kiro", Source: source, PermissionModes: listed}
		for mode, capability := range map[string]string{proto.ModeDefault: "workspace", proto.ModeBypass: "full"} {
			t.Run(source+"/"+mode, func(t *testing.T) {
				r := assistantwire.ResolvedLaunchWire{LegacyLauncher: source, Runtime: "kiro", Capability: capability, LegacyMode: mode}
				if proto.RuntimeEngine(source) {
					r.Host = source
				}
				if !permconfirm.SupportsConfirmedMode("", r, kiro, mode) {
					t.Fatalf("advertised %s should be confirmable", mode)
				}
				p := assistantwire.TaskPermissionPreview{Revision: "v1", Workspace: "/work"}
				permconfirm.FillTarget(&p, "box", "", r, kiro)
				permconfirm.EvaluateResolvedPermission(&p, "box", "", r, kiro, false, false, true,
					mode, capability, "", "", "", proto.ModeDefault, &mode,
					func() string { return proto.ModeDefault }, func() bool { return false })
				if p.Reason != "" || p.Effective != mode {
					t.Fatalf("preview = %+v", p)
				}
				validate := func(fit models.StartAgent) error {
					return permconfirm.ValidateTaskPermissionStart(&p, false, mode, capability, "box", "", "/work", "", r, fit)
				}
				if err := validate(kiro); err != nil {
					t.Fatal(err)
				}
				changed := kiro
				changed.PermissionModes &^= proto.PermissionModeSetOf(mode)
				if !errors.Is(validate(changed), permconfirm.ErrExecutionPermissionChanged) {
					t.Error("start accepted a withdrawn mode")
				}
				changed = kiro
				changed.Source = "zshrc"
				if !errors.Is(validate(changed), permconfirm.ErrExecutionPermissionChanged) {
					t.Error("start accepted a terminal wrapper")
				}
			})
		}

		t.Run(source+"/auto_accept", func(t *testing.T) {
			autoAccept := kiro
			autoAccept.AutoAccept = true
			r := assistantwire.ResolvedLaunchWire{LegacyLauncher: source, Runtime: "kiro", Capability: "full", LegacyMode: proto.ModeBypass}
			if proto.RuntimeEngine(source) {
				r.Host = source
			}
			if !permconfirm.SupportsConfirmedMode("", r, autoAccept, proto.ModeBypass) {
				t.Fatal("auto-accept kiro runtime should confirm bypassPermissions")
			}
			if permconfirm.SupportsConfirmedMode("", r, autoAccept, proto.ModeDefault) {
				t.Fatal("auto-accept kiro runtime must not confirm default")
			}
		})

		t.Run(source+"/workspace_ceiling", func(t *testing.T) {
			r := assistantwire.ResolvedLaunchWire{LegacyLauncher: source, Runtime: "kiro", Capability: "workspace", LegacyMode: proto.ModeBypass}
			if proto.RuntimeEngine(source) {
				r.Host = source
			}
			bypass := proto.ModeBypass
			p := assistantwire.TaskPermissionPreview{Revision: "v1", Workspace: "/work"}
			permconfirm.FillTarget(&p, "box", "", r, kiro)
			permconfirm.EvaluateResolvedPermission(&p, "box", "", r, kiro, false, false, true,
				proto.ModeBypass, "workspace", "", "", "", proto.ModeDefault, &bypass,
				func() string { return proto.ModeDefault }, func() bool { return false })
			if p.Reason != "unsupported" || !slices.Equal(p.AllowedModes, []string{proto.ModeDefault, proto.ModeBypass}) {
				t.Fatalf("workspace bypass preview = %+v, want unsupported accepting default and bypassPermissions", p)
			}
			refusal := permconfirm.RefuseUnstartable(p, p.AllowedModes, "workspace", false, permconfirm.OutcomeNotSaved)
			if refusal == nil || !strings.Contains(refusal.Error(), "capability=workspace (default), capability=full (bypassPermissions)") {
				t.Fatalf("refusal = %v", refusal)
			}
			confirmed := assistantwire.TaskPermissionPreview{
				Revision: "v1", Workspace: "/work", Requested: proto.ModeBypass, Effective: proto.ModeBypass,
				AllowedModes: []string{proto.ModeBypass}, Source: "explicit",
			}
			permconfirm.FillTarget(&confirmed, "box", "", r, kiro)
			if !errors.Is(permconfirm.ValidateTaskPermissionStart(&confirmed, false, proto.ModeBypass, "workspace", "box", "", "/work", "", r, kiro), permconfirm.ErrExecutionPermissionChanged) {
				t.Fatal("start accepted bypassPermissions above workspace ceiling")
			}
		})

		t.Run(source+"/owner_confirm_cannot_bypass", func(t *testing.T) {
			r := assistantwire.ResolvedLaunchWire{LegacyLauncher: source, Runtime: "kiro", Capability: "workspace", LegacyMode: "acceptEdits"}
			if proto.RuntimeEngine(source) {
				r.Host = source
			}
			p := assistantwire.TaskPermissionPreview{
				Revision: "v1", Workspace: "/work", Reason: "unverified",
				Source: permconfirm.OwnerConfirmedSource, Requested: "acceptEdits", Effective: "acceptEdits",
				AllowedModes: []string{"acceptEdits"},
			}
			permconfirm.FillTarget(&p, "box", "", r, kiro)
			if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, false, "acceptEdits", "workspace", "box", "", "/work", "", r, kiro), permconfirm.ErrExecutionPermissionChanged) {
				t.Fatal("owner confirmation bypassed SupportsConfirmedMode for kiro")
			}
		})
	}
}

func TestKiroConfirmationRejectsUnprovenModes(t *testing.T) {
	listed := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, "acceptEdits", "auto", proto.ModeBypass)
	for _, engine := range []string{"", proto.EngineHerdr, proto.EnginePaseo} {
		for _, tc := range []struct {
			source, snapshot, launcher string
			modes                      proto.PermissionModeSet
		}{
			{"path", "kiro", "kiro", 0},
			{"kiro", "kiro", "kiro", 0},
			{"kiro", "", "kiro", listed},
			{"", "kiro", "kiro", listed},
			{"zshrc", "kiro", "kiro", listed},
			{"path", "kiro", "kiro", listed},
			{"persona", "kiro", "kiro", listed},
			{"builtin", "kiro", "kiro", listed},
			{proto.ExternalLauncherSource, "kiro", "kiro", listed},
			{"kiro", "kiro", proto.ExternalLauncherName("shell", "kiro"), listed},
		} {
			fit := models.StartAgent{Agent: "kiro", Snapshot: tc.snapshot, Source: tc.source, PermissionModes: tc.modes}
			r := assistantwire.ResolvedLaunchWire{LegacyLauncher: tc.launcher, Runtime: "kiro"}
			for _, mode := range listed.List() {
				if permconfirm.SupportsConfirmedMode(engine, r, fit, mode) {
					t.Errorf("%s: %+v unexpectedly confirmed %s", engine, tc, mode)
				}
			}
		}
		kiro := models.StartAgent{Agent: "kiro", Snapshot: "kiro", Source: "kiro", PermissionModes: listed}
		r := assistantwire.ResolvedLaunchWire{LegacyLauncher: "kiro", Runtime: "kiro", Capability: "workspace", LegacyMode: proto.ModeBypass}
		for _, mode := range []string{"auto", "acceptEdits"} {
			if permconfirm.SupportsConfirmedMode(engine, r, kiro, mode) {
				t.Errorf("%s: unexpected confirmation of %s", engine, mode)
			}
		}
		p := assistantwire.TaskPermissionPreview{Revision: "v1", Workspace: "/work"}
		permconfirm.FillTarget(&p, "box", engine, r, kiro)
		bypass := proto.ModeBypass
		permconfirm.EvaluateResolvedPermission(&p, "box", engine, r, kiro, false, false, true,
			proto.ModeBypass, "workspace", "", "", "", proto.ModeDefault, &bypass,
			func() string { return proto.ModeDefault }, func() bool { return false })
		if p.Reason != "unsupported" || !slices.Equal(p.AllowedModes, []string{proto.ModeDefault, proto.ModeBypass}) {
			t.Errorf("%s: accepted modes = %+v, want only default and bypassPermissions", engine, p)
		}
	}
}

func TestKiroPlanModeIsReadonlyOnly(t *testing.T) {
	// Default Kiro runtime advertises default and bypassPermissions only (no plan mode in permission_modes).
	withoutPlan := models.StartAgent{Agent: "kiro", Snapshot: "kiro", Source: "kiro", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass)}
	roLaunch := assistantwire.ResolvedLaunchWire{LegacyLauncher: "kiro", Runtime: "kiro", Capability: "readonly", LegacyMode: proto.ModePlan}
	plan := proto.ModePlan
	var p assistantwire.TaskPermissionPreview
	permconfirm.EvaluateResolvedPermission(&p, "box", "", roLaunch, withoutPlan, true, true, true,
		"", "readonly", "", "", "", proto.ModeDefault, &plan,
		func() string { return proto.ModeDefault }, func() bool { return false })
	if p.Reason != "unsupported" {
		t.Fatalf("unlisted plan mode should be unsupported in permconfirm, got %+v", p)
	}

	// If a Kiro runtime ever advertises plan, it can confirm readonly only — never a writable ExitPlanMode phase.
	withPlan := models.StartAgent{Agent: "kiro", Snapshot: "kiro", Source: "kiro", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)}
	p = assistantwire.TaskPermissionPreview{Revision: "v1", Workspace: "/work"}
	permconfirm.FillTarget(&p, "box", "", roLaunch, withPlan)
	permconfirm.EvaluateResolvedPermission(&p, "box", "", roLaunch, withPlan, true, true, true,
		"", "readonly", "", "", "", proto.ModeDefault, &plan,
		func() string { return proto.ModeDefault }, func() bool { return false })
	if p.Reason != "" || p.Effective != proto.ModePlan {
		t.Fatalf("advertised readonly plan preview = %+v", p)
	}
	if err := permconfirm.ValidateTaskPermissionStart(&p, true, proto.ModePlan, "readonly", "box", "", "/work", "", roLaunch, withPlan); err != nil {
		t.Fatalf("advertised readonly plan start failed: %v", err)
	}
	if !errors.Is(permconfirm.ValidateTaskPermissionStart(&p, true, proto.ModePlan, "readonly", "box", "", "/work", "", roLaunch, withoutPlan), permconfirm.ErrExecutionPermissionChanged) {
		t.Fatal("start accepted a withdrawn plan mode")
	}

	writablePlan := assistantwire.ResolvedLaunchWire{LegacyLauncher: "kiro", Runtime: "kiro", Capability: "workspace", LegacyMode: proto.ModePlan}
	wp := assistantwire.TaskPermissionPreview{Revision: "v1", Workspace: "/work"}
	permconfirm.FillTarget(&wp, "box", "", writablePlan, withPlan)
	permconfirm.EvaluateResolvedPermission(&wp, "box", "", writablePlan, withPlan, false, false, true,
		"", "plan", "", "", "", proto.ModeDefault, &plan,
		func() string { return proto.ModeDefault }, func() bool { return false })
	if wp.Reason != "unsupported" {
		t.Fatalf("writable capability=plan should be unsupported for kiro, got %+v", wp)
	}
	wpConfirmed := assistantwire.TaskPermissionPreview{
		Revision: "v1", Workspace: "/work", Requested: proto.ModePlan, Effective: proto.ModePlan,
		AllowedModes: []string{proto.ModePlan}, Source: "explicit",
	}
	permconfirm.FillTarget(&wpConfirmed, "box", "", writablePlan, withPlan)
	if !errors.Is(permconfirm.ValidateTaskPermissionStart(&wpConfirmed, false, proto.ModePlan, "plan", "box", "", "/work", "", writablePlan, withPlan), permconfirm.ErrExecutionPermissionChanged) {
		t.Fatal("start accepted writable capability=plan for kiro")
	}
}
