package permconfirm_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func grantPreview(r w.ResolvedLaunchWire, fit models.StartAgent, capability string) w.TaskPermissionPreview {
	p := w.TaskPermissionPreview{Workspace: "/code/app", Reason: "unverified"}
	permconfirm.FillTarget(&p, "box", proto.EngineHerdr, r, fit)
	readonly := capability == "readonly"
	permconfirm.EvaluateResolvedPermission(&p, "box", proto.EngineHerdr, r, fit, readonly, readonly, false,
		"", capability, "", "", "", "", nil, func() string { return proto.ModeDefault }, func() bool { return false })
	p.Revision = permconfirm.Revision(p)
	return p
}

func TestTerminalCodexExecutionOffer(t *testing.T) {
	r := w.ResolvedLaunchWire{Runtime: "codex", LegacyLauncher: "codex", Host: proto.EngineHerdr,
		Capability: "workspace", LegacyMode: "auto", Sources: w.LaunchSourcesWire{Capability: "model_config"}}
	fit := models.StartAgent{Agent: "codex", Snapshot: "codex", Source: "zshrc"}
	p := grantPreview(r, fit, "")
	if p.Source != "agent" || p.Requested != "auto" || p.Reason != "unsupported" || p.Effective != "" ||
		!slices.Equal(p.AllowedModes, []string{proto.ModeBypass}) || permconfirm.IsNativeConfirmation(p) {
		t.Fatalf("ordinary plan must not confirm Auto: %+v", p)
	}
	at := time.Unix(42, 0).UTC()
	o := permconfirm.BuildExecutionOffer(p, "session", at, "scope")
	if o.Mode != proto.ModeBypass || o.Source != "once" || o.Reason != "" || !slices.Equal(o.AllowedModes, []string{proto.ModeBypass}) {
		t.Fatalf("one-time grant offer: %+v", o)
	}
	old := permconfirm.Revision([]any{p.Revision, "session", at, "scope"})
	for _, answer := range []struct {
		rev              string
		owner, byDefault bool
	}{
		{old, true, false}, {o.Revision, false, false}, {o.Revision, true, true},
	} {
		ctx := permconfirm.WithExecution(t.Context(), o.Mode, answer.rev)
		if _, err := permconfirm.CheckExecutionMode(ctx, answer.owner, answer.byDefault, "", "", true, true, o,
			func() *w.TodoExecutionPermission { return o }); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("accepted stale or unauthorized answer %+v: %v", answer, err)
		}
	}
	for _, capability := range []string{"readonly", "workspace", "plan"} {
		if got := permconfirm.BuildExecutionOffer(grantPreview(r, fit, capability), "session", at, "scope"); len(got.AllowedModes) != 0 {
			t.Errorf("%s offered execution: %+v", capability, got)
		}
	}
	fit.PermissionModes = proto.PermissionModeSetOf("auto", proto.ModeDefault)
	if got := permconfirm.BuildExecutionOffer(grantPreview(r, fit, ""), "session", at, "scope"); len(got.AllowedModes) != 0 {
		t.Fatalf("launcher excludes Full access: %+v", got)
	}
}

// Every mode on the owner card must survive the same launch checks as a bound
// continuation. Never infer an extra mode from the agent name or a support list.
func TestRapidExecutionOfferToStart(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agent := rapid.SampledFrom([]string{"codex", "cursor", "agy", "claude", "kiro", "pi", "other", ""}).Draw(rt, "agent")
		fit := models.StartAgent{Agent: agent, Snapshot: rapidDrawSnapshot(rt, agent, "snapshot"),
			Source: rapidDrawSource(rt, "source"), AutoAccept: rapid.Bool().Draw(rt, "auto_accept"),
			PermissionModes: proto.PermissionModeSetOf(rapidDrawAdvertisedSlice(rt, "modes")...)}
		capability := rapid.SampledFrom(rapidCapDraws).Draw(rt, "capability")
		r := w.ResolvedLaunchWire{Runtime: agent, LegacyLauncher: rapidDrawLauncher(rt, agent, "launcher"),
			Host: rapid.SampledFrom(rapidHostDraws).Draw(rt, "host"), LegacyMode: rapid.SampledFrom(rapidAllKnownModes).Draw(rt, "configured"),
			Sources: w.LaunchSourcesWire{Capability: rapid.SampledFrom([]string{"preset", "space_default", "model_config"}).Draw(rt, "layer")}}
		r.Capability = dispatchcap.ModeRequiredCeiling(r.LegacyMode)
		p := grantPreview(r, fit, capability)
		o := permconfirm.BuildExecutionOffer(p, "session", time.Time{}, "scope")
		blocked := capability == "readonly" || capability == "plan" || r.LegacyMode == proto.ModePlan ||
			fit.Snapshot == "" || fit.Snapshot != agent || p.Source == "native"
		if blocked && len(o.AllowedModes) != 0 {
			rt.Fatalf("blocked target offered execution: %+v", o)
		}
		if !blocked && len(p.AllowedModes) > 0 && len(o.AllowedModes) == 0 {
			rt.Fatalf("lost all verified choices: %+v -> %+v", p, o)
		}
		for _, mode := range o.AllowedModes {
			if mode == proto.ModePlan || capability == "workspace" && mode == proto.ModeBypass || !slices.Contains(p.AllowedModes, mode) {
				rt.Fatalf("offer escaped preview: %+v -> %+v", p, o)
			}
			if o.Reason != "" && !(o.Reason == "unsupported" && slices.Equal(o.AllowedModes, []string{proto.ModeDefault})) ||
				o.Reason == "" && !slices.Contains(o.AllowedModes, o.Mode) {
				rt.Fatalf("client cannot select this offer: %+v", o)
			}
			ctx := permconfirm.WithExecution(context.Background(), mode, o.Revision)
			verified, err := permconfirm.CheckExecutionMode(ctx, true, false, "", "", true, true, o, func() *w.TodoExecutionPermission { return o })
			if err != nil {
				rt.Fatal(err)
			}
			row := db.TodoDecisionRow{ID: "decision", GrantsExecute: true, SourceMachine: "box"}
			permconfirm.ApplyDecisionProvenance(verified, &row)
			launch := r
			launch.LegacyMode, launch.Capability = mode, dispatchcap.ModeRequiredCeiling(mode)
			if err := permconfirm.ValidateExecutionStart(false, mode, "box", proto.EngineHerdr, "box", row.ID, launch, fit, row, true); err != nil {
				rt.Fatalf("grant %+v failed to start on %+v: %v", row, fit, err)
			}
			row.ExecutionHost += "-changed"
			if err := permconfirm.ValidateExecutionStart(false, mode, "box", proto.EngineHerdr, "box", row.ID, launch, fit, row, true); err == nil {
				rt.Fatal("accepted host drift")
			}
		}
	})
}

func TestExecutionOfferInheritsOnlyConfirmableModes(t *testing.T) {
	all := proto.PermissionModeSetOf(proto.PermissionModes...)
	for _, tc := range []struct {
		agent, host, source string
		listed              proto.PermissionModeSet
		mode, reason        string
		allowed             []string
	}{
		{"codex", "herdr", "codex_app", 0, "auto", "unsupported", nil},
		{"codex", "paseo", "paseo", 0, proto.ModeBypass, "", []string{proto.ModeBypass}},
		{"codex", "orca", "orca", all, "auto", "", []string{"default", "acceptEdits", "auto", proto.ModeBypass}},
		{"cursor", "herdr", "path", 0, proto.ModeBypass, "", []string{proto.ModeBypass}},
		{"agy", "herdr", "path", 0, "acceptEdits", "", []string{"acceptEdits", proto.ModeBypass}},
		{"agy", "companion", "agy", 0, "auto", "unsupported", []string{proto.ModeDefault}},
		{"claude", "herdr", "path", 0, "auto", "", []string{"default", "acceptEdits", "auto", proto.ModeBypass}},
	} {
		r := w.ResolvedLaunchWire{Runtime: tc.agent, LegacyLauncher: tc.agent, Host: tc.host,
			Capability: "workspace", LegacyMode: "auto", Sources: w.LaunchSourcesWire{Capability: "model_config"}}
		fit := models.StartAgent{Agent: tc.agent, Snapshot: tc.agent, Source: tc.source, PermissionModes: tc.listed}
		o := permconfirm.BuildExecutionOffer(grantPreview(r, fit, ""), "session", time.Time{}, "")
		if o.Mode != tc.mode || o.Reason != tc.reason || !slices.Equal(o.AllowedModes, tc.allowed) {
			t.Errorf("%s on %s (%s): %+v", tc.agent, tc.host, tc.source, o)
		}
	}
}
