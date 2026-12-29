package entry

import "testing"

func TestRefreshClaimOwnerProofsUsesCoordinateTRefWithoutUnits(t *testing.T) {
	ref := "agents/host-a/session-synthetic"
	c := &Claims{V: ClaimsVersion, G: []ClaimGroup{{
		P: []ClaimCoord{{RK: "agents", T: ref, Ow: -1}},
	}}}
	evs := []Evidence{{
		Ref: ref, Source: SrcAgent, Day: "2026-12-20", N: 1,
		Who: WhoSelf, Role: "user", Authority: AuthDirectSelfStatement,
		SessionClass: SessionDirectHuman,
	}}
	if !RefreshClaimOwnerProofs(c, evs) {
		t.Fatal("refresh reported no change")
	}
	if got := c.G[0].P[0].Ow; got != 1 {
		t.Fatalf("legacy p.T-only coordinate Ow=%d, want 1", got)
	}
}

func TestRefreshClaimOwnerProofsMergesDuplicatesAndRemapsUnitDays(t *testing.T) {
	ref := "agents/host-a/session-synthetic"
	g := ClaimGroup{
		P: []ClaimCoord{
			{RK: "agents", T: ref, Ow: 1},
			{RK: "agents", T: ref, Ow: 0},
		},
		U: []ClaimUnit{{
			R: ref,
			X: []ClaimUnitCoord{
				{I: 0, D: "2026-12-20:0"},
				{I: 1, D: "2026-12-21:0"},
			},
		}},
	}
	c := &Claims{V: ClaimsVersion, G: []ClaimGroup{g}}
	evs := []Evidence{{
		Ref: ref, Source: SrcAgent, Day: "2026-12-20", N: 1,
	}}
	if !RefreshClaimOwnerProofs(c, evs) {
		t.Fatal("refresh reported no change")
	}
	got := c.G[0]
	if len(got.P) != 1 || got.P[0].Ow != -1 {
		t.Fatalf("duplicate coordinates not merged: %+v", got.P)
	}
	if len(got.U) != 1 || len(got.U[0].X) != 1 || got.U[0].X[0].I != 0 {
		t.Fatalf("unit indexes not remapped: %+v", got.U)
	}
	first, last, ok := claimDaysBounds(got.U[0].X[0].D)
	if !ok || claimDayOf(first) != "2026-12-20" || claimDayOf(last) != "2026-12-21" {
		t.Fatalf("unit days not unioned: %q (%d..%d ok=%v)", got.U[0].X[0].D, first, last, ok)
	}
}

func TestRefreshClaimOwnerProofsSortsChangedCoordinatesAndRemapsEachUnit(t *testing.T) {
	refA := "agents/host-a/session-a"
	refB := "agents/host-b/session-b"
	g := ClaimGroup{
		P: []ClaimCoord{
			{S: SrcAgent, RK: "agents", T: refA},
			{S: SrcAgent, RK: "agents", T: refA},
		},
		U: []ClaimUnit{
			{R: refA, X: []ClaimUnitCoord{{I: 0, D: "2026-12-20:0"}}},
			{R: refB, X: []ClaimUnitCoord{{I: 1, D: "2026-12-21:0"}}},
		},
	}
	c := &Claims{V: ClaimsVersion, G: []ClaimGroup{g}}
	evs := []Evidence{
		{
			Ref: refA, Source: SrcAgent, Day: "2026-12-20", N: 1,
			Who: WhoSelf, Role: "user", Authority: AuthDirectSelfStatement,
			SessionClass: SessionDirectHuman,
		},
		{Ref: refB, Source: SrcAgent, Day: "2026-12-21", N: 1},
	}
	RefreshClaimOwnerProofs(c, evs)
	got := c.G[0]
	if len(got.P) != 2 || got.P[0].Ow != -1 || got.P[1].Ow != 1 {
		t.Fatalf("coordinates not sorted by new Ow: %+v", got.P)
	}
	for _, u := range got.U {
		want := 0
		if u.R == refA {
			want = 1
		}
		if len(u.X) != 1 || u.X[0].I != want {
			t.Fatalf("unit %s points at %+v, want index %d", u.R, u.X, want)
		}
	}
}
