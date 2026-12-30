package healthtell

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/identity"
)

type fakeStatusSource struct {
	status healthhost.ProviderStatus
	err    error
	calls  int
}

func (f *fakeStatusSource) ModuleProviderStatus(context.Context) (healthhost.ProviderStatus, error) {
	f.calls++
	return f.status, f.err
}

type fakeScopeSource struct {
	scope string
	ok    bool
	calls int
}

func (f *fakeScopeSource) InstallationScope(string) (string, bool) {
	f.calls++
	return f.scope, f.ok
}

func claimedHealthStatus() healthhost.ProviderStatus {
	return healthhost.ProviderStatus{
		Authority: healthhost.AuthorityClaimed,
		Epoch:     1,
		Matched:   true,
		Enabled:   true,
		Active:    true,
		Provider: &healthhost.Provider{
			Extension:              healthhost.ProviderID,
			StorageKey:             "health-storage-key",
			SpaceID:                "ext-health-space",
			InstallationGeneration: 1735000000000000,
			Version:                "2.0.0",
		},
	}
}

func healthCall() exttools.SpaceCall {
	return exttools.NewSpaceCall(true, identity.SpaceHealth, true, "conv-health", false, false)
}

func TestSpacePolicyAuthorizeCachesStatus(t *testing.T) {
	src := &fakeStatusSource{status: claimedHealthStatus()}
	p := NewSpacePolicy(src)
	call := healthCall()

	d := p.Authorize(context.Background(), call)
	if !d.Allow() {
		t.Fatalf("authorize allowed = false: %+v", d)
	}
	// The 1s snapshot is shared by discovery and execution within one TTL.
	p.Authorize(context.Background(), call)
	if src.calls != 1 {
		t.Fatalf("status calls = %d, want 1 (cached)", src.calls)
	}

	// A denied verdict is also cached for the same short window.
	src.status.Enabled = false
	p.Authorize(context.Background(), call)
	if src.calls != 1 {
		t.Fatalf("disabled status did not invalidate cache: calls = %d", src.calls)
	}
	p.Invalidate()
	d = p.Authorize(context.Background(), call)
	if d.Allow() || d.Reason() != healthhost.ReasonAuthority {
		t.Fatalf("disabled verdict = %+v, want authority denial", d)
	}
}

func TestSpacePolicyStatusErrorFailsClosed(t *testing.T) {
	src := &fakeStatusSource{err: errors.New("store unavailable")}
	p := NewSpacePolicy(src)
	d := p.Authorize(context.Background(), healthCall())
	if d.Allow() || d.Reason() != healthhost.ReasonAuthority {
		t.Fatalf("decision = %+v, want fail-closed authority", d)
	}
	b, d := p.HealthBinding(context.Background(), healthCall())
	if d.Allow() || b.Valid() {
		t.Fatalf("binding must be empty when status read fails: %+v", d)
	}
}

func TestNewSpacePolicyNilSourcesFailClosed(t *testing.T) {
	p := NewSpacePolicy(nil)
	if d := p.Authorize(context.Background(), healthCall()); d.Allow() {
		t.Fatalf("nil sources must deny, got %+v", d)
	}
	b, d := p.HealthBinding(context.Background(), healthCall())
	if d.Allow() || b.Valid() {
		t.Fatalf("nil sources must yield an invalid binding, got %+v %+v", b, d)
	}
}

func TestHealthBindingPinsLiveGeneration(t *testing.T) {
	status := claimedHealthStatus()
	src := &fakeStatusSource{status: status}
	scopes := &fakeScopeSource{scope: "health-storage-key@1735000000000000", ok: true}
	p := NewSpacePolicy(struct {
		*fakeStatusSource
		*fakeScopeSource
	}{src, scopes})

	b, d := p.HealthBinding(context.Background(), healthCall())
	if !d.Allow() || !b.Valid() {
		t.Fatalf("binding invalid: %+v decision=%+v", b, d)
	}
	if b.Space() != identity.SpaceHealth || b.Kind() != identity.SpaceHealth ||
		b.Extension() != healthhost.ProviderID || b.Installation() != scopes.scope {
		t.Fatalf("binding = %+v", b)
	}
	if scopes.calls != 1 {
		t.Fatalf("scope reads = %d", scopes.calls)
	}

	// HealthBinding reflects the scope the live source reports; a scope mismatch against a previously issued
	// binding is enforced by Admit (reinstall generation change), not by re-reading the source here.
	scopes.scope = "health-storage-key@1735000000999999"
	b, d = p.HealthBinding(context.Background(), healthCall())
	if !d.Allow() || b.Installation() != scopes.scope {
		t.Fatalf("binding should track live scope: %+v %+v", b, d)
	}
	scopes.ok = false
	_, d = p.HealthBinding(context.Background(), healthCall())
	if d.Allow() || d.Reason() != healthhost.ReasonInstallation {
		t.Fatalf("missing scope decision = %+v", d)
	}
}

func TestHealthBindingDeniedByPredicate(t *testing.T) {
	src := &fakeStatusSource{status: claimedHealthStatus()}
	scopes := &fakeScopeSource{scope: "k@1", ok: true}
	p := NewSpacePolicy(struct {
		*fakeStatusSource
		*fakeScopeSource
	}{src, scopes})

	call := exttools.NewSpaceCall(false, identity.SpaceHealth, true, "conv-health", false, false)
	if _, d := p.HealthBinding(context.Background(), call); d.Allow() || d.Reason() != healthhost.ReasonNotAssistant {
		t.Fatalf("coding agent decision = %+v", d)
	}
	if scopes.calls != 0 {
		t.Fatal("scope must not be read for a denied caller")
	}

	call = exttools.NewSpaceCall(true, identity.SpaceHealth, true, "conv-health", true, false)
	if _, d := p.HealthBinding(context.Background(), call); d.Allow() || d.Reason() != healthhost.ReasonGuest {
		t.Fatalf("guest decision = %+v", d)
	}

	call = exttools.NewSpaceCall(true, "travel", true, "conv-health", false, false)
	if _, d := p.HealthBinding(context.Background(), call); d.Allow() || d.Reason() != healthhost.ReasonWrongSpace {
		t.Fatalf("wrong space decision = %+v", d)
	}
}

func TestBoundClassifiesDeviceTools(t *testing.T) {
	for _, name := range healthhost.DeviceToolNames() {
		if !Bound(healthhost.ProviderID, name) {
			t.Errorf("Bound(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"health_intake", "health_strength", "other_tool", "health_devices_query"} {
		if name == "health_devices_query" {
			continue
		}
		if Bound(healthhost.ProviderID, name) {
			t.Errorf("Bound(%q) = true, want false (legacy tools keep host wiring)", name)
		}
	}
	if Bound("other.extension", healthhost.DeviceQueryTool) {
		t.Error("another extension must not be bound to the Health space")
	}
}

func TestAdmitRequiresExactLiveBinding(t *testing.T) {
	status := claimedHealthStatus()
	src := &fakeStatusSource{status: status}
	scope := "health-storage-key@1735000000000000"
	scopes := &fakeScopeSource{scope: scope, ok: true}
	p := NewSpacePolicy(struct {
		*fakeStatusSource
		*fakeScopeSource
	}{src, scopes})
	call := healthCall()
	binding := connector.NewSpaceBinding(identity.SpaceHealth, identity.SpaceHealth, healthhost.ProviderID, scope)

	if !p.Admit(context.Background(), healthhost.ProviderID, healthhost.DeviceQueryTool, call, binding) {
		t.Fatal("valid live binding must admit")
	}

	cases := []struct {
		name      string
		extension string
		tool      string
		binding   connector.SpaceBinding
		newCall   func() exttools.SpaceCall
	}{
		{"other extension", "other.extension", healthhost.DeviceQueryTool, binding, nil},
		{"legacy tool", healthhost.ProviderID, "health_intake", binding, nil},
		{"wrong space", healthhost.ProviderID, healthhost.DeviceQueryTool,
			connector.NewSpaceBinding("travel", identity.SpaceHealth, healthhost.ProviderID, scope), nil},
		{"wrong extension in binding", healthhost.ProviderID, healthhost.DeviceQueryTool,
			connector.NewSpaceBinding(identity.SpaceHealth, identity.SpaceHealth, "other", scope), nil},
		{"invalid binding", healthhost.ProviderID, healthhost.DeviceQueryTool,
			connector.NewSpaceBinding(identity.SpaceHealth, "", healthhost.ProviderID, scope), nil},
		{"stale generation", healthhost.ProviderID, healthhost.DeviceQueryTool,
			connector.NewSpaceBinding(identity.SpaceHealth, identity.SpaceHealth, healthhost.ProviderID, "k@1"), nil},
		{"denied caller", healthhost.ProviderID, healthhost.DeviceQueryTool, binding,
			func() exttools.SpaceCall {
				return exttools.NewSpaceCall(true, identity.SpaceHealth, true, "", false, false)
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := healthCall()
			if tc.newCall != nil {
				call = tc.newCall()
			}
			if p.Admit(context.Background(), tc.extension, tc.tool, call, tc.binding) {
				t.Fatal("Admit = true, want false")
			}
		})
	}

	// Revoked/disabled install flips the shared predicate even with a still-valid binding object.
	src.status.Enabled = false
	if p.Admit(context.Background(), healthhost.ProviderID, healthhost.DeviceQueryTool, call, binding) {
		t.Fatal("disabled install must not admit")
	}
}

func TestAdmitEvidenceMapping(t *testing.T) {
	call := AdmitEvidence(true, identity.SpaceHealth, true, "sess", false, true)
	ev := Evidence(call)
	if !ev.Assistant() || ev.Space() != identity.SpaceHealth || !ev.SpaceKnown() || ev.SessionID() != "sess" || !ev.Visitor() {
		t.Fatalf("evidence mapping wrong: %+v", ev)
	}
	if ev.Guest() {
		t.Fatal("guest must not be set")
	}
}

// Guard against accidental TTL growth or clock-dependent caching that could stall reinstall detection.
func TestSpacePolicyTTLIsShort(t *testing.T) {
	if spaceStatusTTL > 2*time.Second {
		t.Fatalf("status cache TTL %v too long; reinstall detection must be prompt", spaceStatusTTL)
	}
}
