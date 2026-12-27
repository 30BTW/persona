package dispatchcap

import (
	"errors"
	"testing"
)

func TestPlanCapabilityIsWorkspaceNotReadonly(t *testing.T) {
	cases := []struct {
		name                   string
		readonly               bool
		permission, capability string
		wantReadonly           bool
	}{
		{"explicit plan capability", false, "", "plan", false},
		{"explicit plan with plan mode", false, "plan", "plan", false},
		{"workspace with plan mode", false, "plan", "workspace", false},
		{"full with plan mode", false, "plan", "full", false},
		{"legacy permission plan", false, "plan", "", true},
		{"explicit readonly wins", false, "default", "readonly", true},
		{"readonly flag wins over plan", true, "default", "plan", true},
		{"ordinary writable", false, "default", "workspace", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadonlyIntent(tc.readonly, tc.permission, tc.capability); got != tc.wantReadonly {
				t.Fatalf("ReadonlyIntent = %v, want %v", got, tc.wantReadonly)
			}
		})
	}
}

func TestCeilingCoversAndSources(t *testing.T) {
	if !Covers("readonly", "readonly") || Covers("readonly", "workspace") || Covers("workspace", "full") {
		t.Fatal("ceiling ordering is wrong")
	}
	if !Covers("workspace", "plan") || !Covers("full", "plan") {
		t.Fatal("plan must request only a workspace ceiling")
	}
	if Covers("bogus", "workspace") || Covers("workspace", "bogus") {
		t.Fatal("unknown levels must not cover")
	}
	if ModeRequiredCeiling("default") != "workspace" || ModeRequiredCeiling("bypassPermissions") != "full" {
		t.Fatal("permission mode requirements are wrong")
	}
}

func TestWorkspacePlanThenNeverEscalatesToBypass(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"bypassPermissions", "default"}, {"plan", "default"}, {"workspace", "default"}, {"", "default"},
		{"default", "default"}, {"acceptEdits", "acceptEdits"}, {"auto", "auto"},
	} {
		if got := WorkspacePlanThen(tc.in); got != tc.want {
			t.Fatalf("WorkspacePlanThen(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTrustedSessionCeiling(t *testing.T) {
	for _, tc := range []struct {
		trusted bool
		mode    string
		level   string
		source  string
	}{
		{true, "", "full", "assistant_default"},
		{true, "plan", "readonly", "session_mode"},
		{true, "default", "workspace", "session_mode"},
		{true, "acceptEdits", "workspace", "session_mode"},
		{true, "auto", "workspace", "session_mode"},
		{true, "bypassPermissions", "full", "session_mode"},
		{false, "bypassPermissions", "readonly", "unverified"},
		{false, "", "readonly", "unverified"},
	} {
		level, source := TrustedSessionCeiling(tc.trusted, tc.mode)
		if level != tc.level || source != tc.source {
			t.Fatalf("TrustedSessionCeiling(%v,%q) = %q/%q, want %q/%q", tc.trusted, tc.mode, level, source, tc.level, tc.source)
		}
	}
}

func TestPlanThenAndRequiredCeiling(t *testing.T) {
	for _, tc := range []struct{ capability, then, want string }{
		{"plan", "bypassPermissions", "default"},
		{"workspace", "acceptEdits", "acceptEdits"},
		{"readonly", "plan", ""},
		{"full", "plan", "default"},
		{"full", "default", "default"},
	} {
		if got := PlanThenAfterApproval(tc.capability, tc.then); got != tc.want {
			t.Fatalf("PlanThenAfterApproval(%q,%q) = %q, want %q", tc.capability, tc.then, got, tc.want)
		}
	}
	if got := RequiredTaskCeiling(false, "default", "plan", false); got != "workspace" {
		t.Fatalf("capability=plan task need = %q", got)
	}
	if got := RequiredTaskCeiling(true, "plan", "", false); got != "readonly" {
		t.Fatalf("legacy readonly task need = %q", got)
	}
	if got := RequiredTaskCeiling(false, "bypassPermissions", "workspace", false); got != "full" {
		t.Fatalf("bypass task need = %q", got)
	}
	if PlanCeilingRank("workspace") != 1 || PlanCeilingRank("full") != 2 || PlanCeilingRank("readonly") != 0 {
		t.Fatal("plan ceiling rank mapping is wrong")
	}
}

func TestPlanEchoAndRuntimeSupport(t *testing.T) {
	if got := Echo("workspace", "plan"); got != " [capability=plan, permission_mode=plan]" {
		t.Fatalf("plan echo = %q", got)
	}
	if got := Echo("readonly", "plan"); got != " [capability=readonly, permission_mode=plan]" {
		t.Fatalf("readonly plan echo = %q", got)
	}
	for _, rt := range []string{"claude", "codex"} {
		if !PlanRuntimeSupported(rt) {
			t.Errorf("%s should support a plan phase", rt)
		}
	}
	for _, rt := range []string{"agy", "pi", "cursor", "opencode", "traex", "omp"} {
		if PlanRuntimeSupported(rt) {
			t.Errorf("%s must fail closed for capability=plan", rt)
		}
	}
}

func TestInheritFullAccessOverBareWorkspace(t *testing.T) {
	cases := []struct {
		name               string
		capability         string
		permission         string
		readonly           bool
		explicitGlobalTier string
		callerCeiling      string
		callerRestricted   bool
		boundContinuation  bool
		want               string
	}{
		{
			name:               "bare workspace under explicit global full access clears to inherit",
			capability:         "workspace",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "",
		},
		{
			name:               "case and whitespace insensitive bare workspace clears",
			capability:         " WorkSpace ",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "",
		},
		{
			name:               "explicit acceptEdits permission keeps workspace ceiling",
			capability:         "workspace",
			permission:         "acceptEdits",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "workspace",
		},
		{
			name:               "explicit default permission keeps workspace ceiling",
			capability:         "workspace",
			permission:         "default",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "workspace",
		},
		{
			name:               "explicit bypassPermissions keeps workspace ceiling for refusal",
			capability:         "workspace",
			permission:         "bypassPermissions",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "workspace",
		},
		{
			name:               "unset global tier fails closed and keeps workspace",
			capability:         "workspace",
			explicitGlobalTier: "",
			callerCeiling:      "full",
			want:               "workspace",
		},
		{
			name:               "non-full global tier keeps workspace",
			capability:         "workspace",
			explicitGlobalTier: TierAcceptEdits,
			callerCeiling:      "full",
			want:               "workspace",
		},
		{
			name:               "auto global tier keeps workspace",
			capability:         "workspace",
			explicitGlobalTier: TierAuto,
			callerCeiling:      "full",
			want:               "workspace",
		},
		{
			name:               "reduced caller ceiling fails closed and keeps workspace",
			capability:         "workspace",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "workspace",
			want:               "workspace",
		},
		{
			name:               "readonly caller ceiling fails closed and keeps workspace",
			capability:         "workspace",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "readonly",
			want:               "workspace",
		},
		{
			name:               "restricted caller (guest/inbox/taint) fails closed and keeps workspace",
			capability:         "workspace",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			callerRestricted:   true,
			want:               "workspace",
		},
		{
			name:               "readonly task fails closed and keeps workspace",
			capability:         "workspace",
			readonly:           true,
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "workspace",
		},
		{
			name:               "bound continuation fails closed and keeps workspace",
			capability:         "workspace",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			boundContinuation:  true,
			want:               "workspace",
		},
		{
			name:               "capability=plan is never cleared",
			capability:         "plan",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "plan",
		},
		{
			name:               "capability=readonly is never cleared",
			capability:         "readonly",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "readonly",
		},
		{
			name:               "capability=full is untouched",
			capability:         "full",
			explicitGlobalTier: TierFullAccess,
			callerCeiling:      "full",
			want:               "full",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := InheritFullAccessOverBareWorkspace(
				tc.capability, tc.permission, tc.readonly,
				tc.explicitGlobalTier, tc.callerCeiling,
				tc.callerRestricted, tc.boundContinuation,
			)
			if got != tc.want {
				t.Fatalf("InheritFullAccessOverBareWorkspace() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTodoHasReadonlyHistory(t *testing.T) {
	errNotInPlan := errors.New("not in plan")
	errStore := errors.New("store read error")
	isNotInPlan := func(err error) bool { return errors.Is(err, errNotInPlan) }
	noAgents := func(int) bool { return false }
	noPlan := func() (bool, error) { return false, errNotInPlan }
	noHistory := func() (bool, error) { return false, nil }

	for _, tc := range []struct {
		name              string
		stageRO, stageOrg bool
		stageErr          error
		predNeeds         bool
		agentCount        int
		agentRO           func(int) bool
		hasPlanScope      bool
		curPlan           func() (bool, error)
		histPlans         func() (bool, error)
		wantRO            bool
		wantErr           bool
	}{
		{name: "clean writable todo", hasPlanScope: true, curPlan: noPlan, histPlans: noHistory},
		{name: "stage readonly", stageRO: true, wantRO: true},
		{name: "stage readonly origin", stageOrg: true, wantRO: true},
		{name: "stage error fails closed", stageErr: errStore, wantRO: true},
		{name: "predecessor needs approval", predNeeds: true, wantRO: true},
		{name: "earlier linked standalone readonly agent", agentCount: 2, agentRO: func(i int) bool { return i == 0 }, wantRO: true},
		{name: "current plan readonly", hasPlanScope: true, curPlan: func() (bool, error) { return true, nil }, histPlans: noHistory, wantRO: true},
		{name: "current plan lookup error fails closed and propagates", hasPlanScope: true, curPlan: func() (bool, error) { return false, errStore }, histPlans: noHistory, wantRO: true, wantErr: true},
		{name: "older readonly plan hidden behind writable current plan", hasPlanScope: true, curPlan: func() (bool, error) { return false, nil }, histPlans: func() (bool, error) { return true, nil }, wantRO: true},
		{name: "history plan lookup error fails closed", hasPlanScope: true, curPlan: noPlan, histPlans: func() (bool, error) { return false, errStore }, wantRO: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agentRO := tc.agentRO
			if agentRO == nil {
				agentRO = noAgents
			}
			curPlan := tc.curPlan
			if curPlan == nil {
				curPlan = noPlan
			}
			histPlans := tc.histPlans
			if histPlans == nil {
				histPlans = noHistory
			}
			gotRO, gotErr := TodoHasReadonlyHistory(tc.stageRO, tc.stageOrg, tc.stageErr, tc.predNeeds, tc.agentCount, agentRO, tc.hasPlanScope, curPlan, isNotInPlan, histPlans)
			if gotRO != tc.wantRO || (gotErr != nil) != tc.wantErr {
				t.Fatalf("got (%v, %v), want (%v, wantErr=%v)", gotRO, gotErr, tc.wantRO, tc.wantErr)
			}
		})
	}
}
