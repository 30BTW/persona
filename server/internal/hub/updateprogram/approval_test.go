package updateprogram

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

func clients(ids ...string) ImpactSet {
	out := ImpactSet{}
	for _, id := range ids {
		out[clientImpact{id: id, build: "10"}] = struct{}{}
	}
	return out
}

func offered(sum string) *update.Published {
	return &update.Published{Manifest: &update.Manifest{Version: "2.0.0", Build: 2, Files: map[string]update.File{"here": {SHA256: sum}}}}
}

// An approval is about one set of files and one set of clients.
func TestApprovalCoversItsReleaseAndClients(t *testing.T) {
	r := offered("a")
	a := NewApproval(r, clients("tablet"))
	for name, tc := range map[string]struct {
		approval *Approval
		release  *update.Published
		impact   ImpactSet
		want     bool
	}{
		"the same, read again": {a, offered("a"), clients("tablet"), true},
		"other files":          {a, offered("b"), clients("tablet"), false},
		"one client more":      {a, r, clients("tablet", "phone"), false},
		"another client":       {a, r, clients("phone"), false},
		"no client":            {a, r, nil, false},
		"no release":           {a, nil, clients("tablet"), false},
		"no approval":          {nil, r, clients("tablet"), false},
	} {
		if got := tc.approval.Covers(tc.release, tc.impact); got != tc.want {
			t.Errorf("%s: covers %t, want %t", name, got, tc.want)
		}
	}
	r.Manifest.Files = offered("b").Manifest.Files
	if a.Covers(r, clients("tablet")) {
		t.Error("a change to the offered release changed what was approved")
	}
}

// Only the answer to the warning that stands now lets an update pass it. Equal content is not enough: the warning may
// have gone away and come back.
func TestApprovalAllowsOnlyItsOwnWarning(t *testing.T) {
	warning := proto.HubUpgradeRiskClientCompatWarning
	given, again := NewApproval(offered("a"), clients("tablet")), NewApproval(offered("a"), clients("tablet"))
	for name, tc := range map[string]struct {
		given, current *Approval
		risk           proto.HubUpgradeRisk
		auto, want     bool
	}{
		"this warning":                    {given: given, current: given, risk: warning, want: true},
		"the same warning again":          {given: given, current: again, risk: warning},
		"not asked before":                {current: given, risk: warning},
		"neither asked nor answered":      {risk: warning},
		"automatic":                       {given: given, current: given, risk: warning, auto: true},
		"no warning":                      {current: given, auto: true, want: true},
		"a hard block is not its concern": {risk: proto.HubUpgradeRiskHardBlock, auto: true, want: true},
	} {
		if got := tc.given.Allows(tc.risk, tc.current, tc.auto); got != tc.want {
			t.Errorf("%s: allows %t, want %t", name, got, tc.want)
		}
	}
}

func TestApprovalTokenEndsWithTimeAndUse(t *testing.T) {
	a, made := NewApproval(offered("a"), nil), 0
	mint := func() string { made++; return string(rune('0' + made)) }
	now := time.Now()
	for _, step := range []struct {
		at   time.Duration
		use  bool
		want string
	}{{0, false, "1"}, {approvalFor - 1, false, "1"}, {approvalFor, false, "2"}, {2*approvalFor - 1, true, "2"}, {2*approvalFor - 1, false, "3"}} {
		if got := a.Token(now.Add(step.at), mint); got != step.want {
			t.Errorf("after %v: token %q, want %q", step.at, got, step.want)
		}
		if step.use {
			a.Spend()
		}
	}
}
