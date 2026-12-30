package healthhost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func claimedStatus() ProviderStatus {
	return ProviderStatus{
		Authority: AuthorityClaimed,
		Epoch:     3,
		Matched:   true,
		Enabled:   true,
		Active:    true,
		Provider: &Provider{
			Extension:              ProviderID,
			StorageKey:             "health-storage-key",
			SpaceID:                "ext-health-space",
			InstallationGeneration: 1735000000000000,
			Version:                "2.0.0",
		},
	}
}

func healthEvidence() ToolEvidence {
	return ToolEvidence{assistant: true, space: identity.SpaceHealth, spaceKnown: true, sessionID: "sess-1"}
}

func TestAuthorizeToolMatrix(t *testing.T) {
	tests := []struct {
		name   string
		status ProviderStatus
		ev     ToolEvidence
		allow  bool
		reason string
	}{
		{"claimed health conversation", claimedStatus(), healthEvidence(), true, ReasonOK},
		{"main conversation", claimedStatus(), func() ToolEvidence {
			e := healthEvidence()
			e.space = ""
			return e
		}(), false, ReasonWrongSpace},
		{"other space", claimedStatus(), func() ToolEvidence {
			e := healthEvidence()
			e.space = "travel"
			return e
		}(), false, ReasonWrongSpace},
		{"unknown space", claimedStatus(), func() ToolEvidence {
			e := healthEvidence()
			e.spaceKnown = false
			return e
		}(), false, ReasonSpaceUnknown},
		{"missing session", claimedStatus(), func() ToolEvidence {
			e := healthEvidence()
			e.sessionID = ""
			return e
		}(), false, ReasonNoConversation},
		{"coding agent", claimedStatus(), func() ToolEvidence {
			e := healthEvidence()
			e.assistant = false
			return e
		}(), false, ReasonNotAssistant},
		{"guest", claimedStatus(), func() ToolEvidence {
			e := healthEvidence()
			e.guest = true
			return e
		}(), false, ReasonGuest},
		{"visitor", claimedStatus(), func() ToolEvidence {
			e := healthEvidence()
			e.visitor = true
			return e
		}(), false, ReasonGuest},
		{"legacy authority", ProviderStatus{Authority: AuthorityLegacy}, healthEvidence(), false, ReasonAuthority},
		{"frozen authority", ProviderStatus{Authority: AuthorityFrozen, Matched: true, Enabled: true}, healthEvidence(), false, ReasonAuthority},
		{"revoked disabled", func() ProviderStatus {
			s := claimedStatus()
			s.Enabled = false
			return s
		}(), healthEvidence(), false, ReasonAuthority},
		{"stopped process", func() ProviderStatus {
			s := claimedStatus()
			s.Active = false
			return s
		}(), healthEvidence(), false, ReasonAuthority},
		{"reinstalled generation mismatch", func() ProviderStatus {
			s := claimedStatus()
			s.Matched = false
			s.Provider.InstallationGeneration = 1735000000999999
			return s
		}(), healthEvidence(), false, ReasonInstallation},
		{"wrong provider extension", func() ProviderStatus {
			s := claimedStatus()
			s.Provider.Extension = "not-health"
			return s
		}(), healthEvidence(), false, ReasonInstallation},
		{"missing provider", func() ProviderStatus {
			s := claimedStatus()
			s.Provider = nil
			return s
		}(), healthEvidence(), false, ReasonInstallation},
		{"unconfirmed evidence cannot be fixed by caller args", claimedStatus(), ToolEvidence{
			assistant: true, space: identity.SpaceHealth, spaceKnown: false, sessionID: "sess-1",
		}, false, ReasonSpaceUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := AuthorizeTool(tc.status, tc.ev)
			if got.Allow() != tc.allow {
				t.Fatalf("Allow = %v, want %v (reason %q)", got.Allow(), tc.allow, got.Reason())
			}
			if got.Reason() != tc.reason {
				t.Fatalf("Reason = %q, want %q", got.Reason(), tc.reason)
			}
			if tc.allow && (got.InstallationID() != "health-storage-key" || got.Generation() != 1735000000000000) {
				t.Fatalf("binding identity = %+v", got)
			}
		})
	}
}

func TestBindingRequiresExactClaim(t *testing.T) {
	if _, ok := Binding(ProviderStatus{Authority: AuthorityClaimed}); ok {
		t.Fatal("empty claimed status must not bind")
	}
	s := claimedStatus()
	b, ok := Binding(s)
	if !ok || b.Space() != identity.SpaceHealth || b.StorageKey() != "health-storage-key" ||
		b.Generation() != 1735000000000000 || b.StorageSpace() != "ext-health-space" {
		t.Fatalf("binding = %+v ok=%v", b, ok)
	}
	// A storage space identity is stable and manager-private; it must not be coerced to the conversation space name.
	if b.StorageSpace() == identity.SpaceHealth {
		t.Fatal("storage space must not equal the builtin conversation space")
	}
}

func TestDeviceWriteTools(t *testing.T) {
	if !DeviceWriteTool(TellReceiveTool) || !DeviceWriteTool(WorkoutReportTool) {
		t.Fatal("tell receive and workout report are writes")
	}
	for _, name := range []string{DeviceQueryTool, TellListTool, WorkoutReceiptTool, Tool, StrengthTool} {
		if DeviceWriteTool(name) {
			t.Fatalf("%s unexpectedly write", name)
		}
	}
}

func TestPluginToolNamesComplete(t *testing.T) {
	want := map[string]bool{
		Tool: false, StrengthTool: false, DeviceQueryTool: false, TellListTool: false,
		TellReceiveTool: false, WorkoutReceiptTool: false, WorkoutReportTool: false,
	}
	for _, name := range PluginToolNames() {
		if _, ok := want[name]; !ok || want[name] {
			t.Fatalf("unexpected or duplicate tool %q", name)
		}
		want[name] = true
	}
	for name, seen := range want {
		if !seen {
			t.Fatalf("missing tool %s", name)
		}
	}
}

type fakeOfferAccess struct {
	known map[string]bool
}

func (f fakeOfferAccess) ToolAccess(name string) (bool, bool) {
	return f.known[name], false
}

func containsName(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

func TestEffectiveAdvertisedToolNamesFiltersOnlyHostDevices(t *testing.T) {
	// LEGACY mode keeps the two preserved core tools and never consults offers.
	legacy := EffectiveAdvertisedToolNames(true, fakeOfferAccess{known: map[string]bool{}})
	if len(legacy) != 2 || !containsName(legacy, Tool) || !containsName(legacy, StrengthTool) {
		t.Fatalf("legacy catalog = %v", legacy)
	}

	// No manager (bare Service in tests) leaves the full claimed catalog intact.
	if got := EffectiveAdvertisedToolNames(false, nil); len(got) != len(PluginToolNames()) {
		t.Fatalf("nil accessor catalog = %v", got)
	}

	// Switching one host contribution off removes only that device name. The two
	// legacy tools stay even though the manager does not know them as offers.
	known := map[string]bool{}
	for _, name := range DeviceToolNames() {
		known[name] = true
	}
	known[TellListTool] = false
	got := EffectiveAdvertisedToolNames(false, fakeOfferAccess{known: known})
	if containsName(got, TellListTool) {
		t.Fatalf("disabled device tool still advertised: %v", got)
	}
	for _, name := range DeviceToolNames() {
		if name == TellListTool {
			continue
		}
		if !containsName(got, name) {
			t.Errorf("enabled device tool %q missing from %v", name, got)
		}
	}
	for _, name := range []string{Tool, StrengthTool} {
		if !containsName(got, name) {
			t.Errorf("core-owned legacy tool %q must stay advertised: %v", name, got)
		}
	}
}

func TestWorkspaceSpaceUsesActiveClaim(t *testing.T) {
	status := claimedStatus()
	module := claimedModule{}
	binding, _ := Binding(status)
	if space, ok := module.WorkspaceSpace(status); !ok || space != binding.Space() {
		t.Fatal("workspace did not use the claimed space")
	}
	status.Active = false
	if _, ok := module.WorkspaceSpace(status); ok {
		t.Fatal("inactive runtime admitted")
	}
}
