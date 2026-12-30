package spacetools

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/hostmodule"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestHostSpaceAllowsDelegatesClaimPolicyWithEvidence(t *testing.T) {
	rec, b := spaceBindingFixture()
	p := spaceOfferFixture(rec)
	c := exttools.NewSpaceCall(true, b.Space(), true, "conversation", false, false)
	const name = "samplex_find"
	called := 0
	allow := true
	g := Gate{
		bound: func(id, tool string) bool { return id == rec.ID && tool == name },
		admit: func(_ context.Context, id, tool string, call exttools.SpaceCall, binding connector.SpaceBinding) bool {
			called++
			if id != rec.ID || tool != name || call != c || binding != b {
				t.Fatal("host evidence changed")
			}
			return allow
		},
	}
	if !g.HostBound(rec.ID, name) || g.HostBound("other", name) || g.HostBound(rec.ID, "other") {
		t.Fatal("unexpected host classification")
	}
	if _, ok := g.Admit(t.Context(), p, name, c, b); !ok || called != 1 {
		t.Fatal("matching binding denied")
	}
	allow = false
	if _, ok := g.Admit(t.Context(), p, name, c, b); ok || called != 2 {
		t.Fatal("track kind bypassed host denial")
	}
	if _, ok := g.Admit(t.Context(), p, "other", c, b); !ok || called != 2 {
		t.Fatal("ordinary track should use its grant")
	}
	p.Record.Enabled = false
	if _, ok := g.Admit(t.Context(), p, name, c, b); ok || called != 2 {
		t.Fatal("disabled record reached host")
	}
	p.Record.Enabled = true
	p.Record.InstalledAt = rec.InstalledAt.Add(time.Microsecond)
	if _, ok := g.Admit(t.Context(), p, name, c, b); ok || called != 2 {
		t.Fatal("stale record reached host")
	}
}

func TestScopeAllowsHostSpaceMatrix(t *testing.T) {
	r, b := spaceBindingFixture()
	p := &extension.Extension{Record: r}
	gate := Gate{
		bound: func(string, string) bool { return true },
		admit: func(context.Context, string, string, exttools.SpaceCall, connector.SpaceBinding) bool { return true },
	}
	for _, tc := range []struct {
		name   string
		caller exttools.SpaceCall
	}{
		{"main", exttools.NewSpaceCall(true, "", true, "c", false, false)},
		{"direction", exttools.NewSpaceCall(true, "work", true, "c", false, false)},
		{"agent", exttools.NewSpaceCall(false, b.Space(), true, "c", false, false)},
		{"guest", exttools.NewSpaceCall(true, b.Space(), true, "c", true, false)},
		{"visitor", exttools.NewSpaceCall(true, b.Space(), true, "c", false, true)},
		{"unknown", exttools.NewSpaceCall(true, b.Space(), false, "c", false, false)},
		{"missing session", exttools.NewSpaceCall(true, b.Space(), true, "", false, false)},
		{"blank session", exttools.NewSpaceCall(true, b.Space(), true, " ", false, false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.caller
			if _, ok := gate.Admit(t.Context(), p, "read", c, b); ok {
				t.Fatal("discovered")
			}
			ctx := connector.WithSpaceToolCallScope(t.Context(), c.Assistant(), c.Space(), c.Known() && !c.Visitor(), c.Guest(), c.SessionID(), b)
			if _, ok := gate.Dispatch(ctx, FromContext(ctx, true), p, "read", true, c.SessionID()); ok {
				t.Fatal("invoked")
			}
		})
	}
}

func TestMcpToolCallAllowedReadsTrustedContext(t *testing.T) {
	r, b := spaceBindingFixture()
	p := &extension.Extension{Record: r}
	gate := Gate{bound: func(string, string) bool { return true },
		admit: func(_ context.Context, _, _ string, c exttools.SpaceCall, got connector.SpaceBinding) bool {
			return c.SessionID() == "c" && got == b
		},
	}
	ctx := connector.WithSpaceToolCallScope(t.Context(), true, b.Space(), true, false, "c", b)
	scope := FromContext(ctx, true)
	if _, ok := gate.Dispatch(ctx, scope, p, "read", true, "c"); !ok {
		t.Fatal("valid context denied")
	}
	if _, ok := gate.Dispatch(ctx, scope, p, "read", false, "c"); ok {
		t.Fatal("agent accepted")
	}
	if _, ok := gate.Dispatch(ctx, scope, p, "read", true, "other"); ok {
		t.Fatal("mismatched session accepted")
	}
	if _, ok := gate.Dispatch(ctx, Scope{}, p, "read", true, "c"); ok {
		t.Fatal("unmarked context accepted")
	}
}

type missingSpacePolicy struct{ modapi.ClaimedModulePolicy }

func (missingSpacePolicy) Contract() modapi.ClaimedModuleContract {
	return modapi.ClaimedModuleContract{ID: "samplex"}
}

func TestMissingClaimPolicyCannotFallBackToTrack(t *testing.T) {
	r, b := spaceBindingFixture()
	p := spaceOfferFixture(r)
	g := Gate{policy: missingSpacePolicy{}}
	c := exttools.NewSpaceCall(true, b.Space(), true, "c", false, false)
	if _, ok := g.Admit(t.Context(), p, "read", c, b); ok {
		t.Fatal("missing policy accepted")
	}
	p.Full = p.Manifest
	p.Manifest = &extension.Manifest{}
	if !(Gate{}).Protected(p, "read") || TrackAllows(p, b) {
		t.Fatal("disabled track escaped protection")
	}
}

func TestHostFamilyWithoutClaimCannotFallBackToMainOrTrack(t *testing.T) {
	r, b := spaceBindingFixture()
	p := spaceOfferFixture(r)
	g := Gate{hostTools: func(string) []hostmodule.HostToolDecl {
		return []hostmodule.HostToolDecl{{ID: "samplex_host"}}
	}}
	c := exttools.NewSpaceCall(true, b.Space(), true, "c", false, false)
	if _, ok := g.Admit(t.Context(), p, "samplex_find", c, b); ok {
		t.Fatal("track substituted for the missing claim")
	}
	p.Manifest = &extension.Manifest{}
	if _, ok := g.Dispatch(t.Context(), Scope{}, p, "samplex_find", true, "c"); ok {
		t.Fatal("unscoped call reached an unclaimed family")
	}
	g.bound = func(string, string) bool { return true }
	g.admit = func(context.Context, string, string, exttools.SpaceCall, connector.SpaceBinding) bool { return true }
	if _, ok := g.Admit(t.Context(), p, "samplex_find", c, b); ok {
		t.Fatal("legacy host callback admitted a new tool")
	}
	if _, ok := g.Admit(t.Context(), p, "samplex_host", c, b); !ok {
		t.Fatal("legacy host offer lost its admission callback")
	}
}
