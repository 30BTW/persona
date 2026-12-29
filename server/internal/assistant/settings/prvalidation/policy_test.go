package prvalidation

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDefaultsAndToggle(t *testing.T) {
	var s Settings
	if !s.RequireDeliveryPR() {
		t.Fatal("default RequireDeliveryPR() = false, want true")
	}
	if got := s.Prefixes(); len(got) != 0 {
		t.Fatalf("default Prefixes() = %v, want empty", got)
	}

	s.SetRequireDeliveryPR(false)
	if s.RequireDeliveryPR() {
		t.Fatal("RequireDeliveryPR() = true after disabling, want false")
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var roundTrip Settings
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if roundTrip.RequireDeliveryPR() {
		t.Fatal("round-tripped RequireDeliveryPR() = true, want false")
	}
}

func TestValidatePrefixes(t *testing.T) {
	got, err := ValidatePrefixes([]string{
		"https://Code.Example.com",
		"https://code.example.com/",
		"http://git.internal.example/team/repo",
	})
	if err != nil {
		t.Fatalf("ValidatePrefixes valid inputs: %v", err)
	}
	want := []string{"https://code.example.com/", "http://git.internal.example/team/repo/"}
	if !slices.Equal(got, want) {
		t.Fatalf("ValidatePrefixes = %v, want %v", got, want)
	}

	badCases := [][]string{
		{""},
		{"   "},
		{"javascript:alert(1)"},
		{"file:///etc/passwd"},
		{"ftp://code.example.com/"},
		{"code.example.com/org/repo"},
		{"https://user:pass@code.example.com/"},
		{"https://code.example.com/?q=1"},
		{"https://code.example.com/#frag"},
		{"https://code.example.com/team/../other"},
		{"https://code.example.com/team/./repo"},
		{"https://code.example.com/team/%2e%2e/other"},
		{"https://code.example.com/\n"},
		{"https:///missing-host"},
	}
	for _, tc := range badCases {
		if _, err := ValidatePrefixes(tc); err == nil {
			t.Errorf("ValidatePrefixes(%v) succeeded, want error", tc)
		}
	}
}

func TestMatchesPRURL(t *testing.T) {
	var s Settings
	if err := s.SetPrefixes([]string{"https://code.example.com", "https://git.example.org/org/repo"}); err != nil {
		t.Fatalf("SetPrefixes: %v", err)
	}

	accepted := []string{
		"https://code.example.com/data/project/merge_requests/571",
		"https://CODE.EXAMPLE.COM/data/project/merge_requests/571",
		"https://git.example.org/org/repo/pull/42",
	}
	for _, u := range accepted {
		if !s.MatchesPRURL(u) {
			t.Errorf("MatchesPRURL(%q) = false, want true", u)
		}
	}

	rejected := []string{
		"",
		"https://code.example.com/",
		"https://code.example.com",
		"https://code.example.com.evil.com/data/project/merge_requests/571",
		"https://git.example.org/org/repo-other/pull/42",
		"https://git.example.org/org/repo/../../other/repo/merge_requests/1",
		"https://git.example.org/org/repo/./pull/42",
		"https://git.example.org/org/repo/%2e%2e/other/pull/42",
		"https://code.example.com/data/project/merge_requests/571?token=secret",
		"https://code.example.com/data/project/merge_requests/571#diff",
		"https://code.example.com/" + strings.Repeat("a", 2050),
		"http://code.example.com/data/project/merge_requests/571",
		"https://other.example.com/data/project/merge_requests/571",
		"javascript:https://code.example.com/pull/1",
		"https://user:pass@code.example.com/data/project/merge_requests/571",
	}
	for _, u := range rejected {
		if s.MatchesPRURL(u) {
			t.Errorf("MatchesPRURL(%q) = true, want false", u)
		}
	}
}

func TestApplyPatch(t *testing.T) {
	var base Settings
	var patch Settings
	patch.SetRequireDeliveryPR(false)
	if err := patch.SetPrefixes([]string{"https://code.example.com/"}); err != nil {
		t.Fatalf("SetPrefixes: %v", err)
	}
	base.Apply(patch)
	if base.RequireDeliveryPR() {
		t.Fatal("base.RequireDeliveryPR() = true, want false")
	}
	if !slices.Equal(base.Prefixes(), []string{"https://code.example.com/"}) {
		t.Fatalf("base.Prefixes() = %v, want [https://code.example.com/]", base.Prefixes())
	}
}

type memHost struct{ s Settings }

func (h *memHost) PRValidationSettings(context.Context) Settings { return h.s }
func (h *memHost) UpdatePRValidationSettings(_ context.Context, fn func(*Settings) error) error {
	return fn(&h.s)
}

func TestValidateCriterionPR(t *testing.T) {
	customURL := "https://code.example.com/data/project/merge_requests/571"

	// Default rejects non-GitHub URLs with the original message.
	var empty Settings
	a := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: customURL}
	if err := empty.ValidateCriterionPR(&a, false, nil); err == nil || !strings.Contains(err.Error(), `pull-request URL required: kind "pr" takes a GitHub pull request`) {
		t.Fatalf("default ValidateCriterionPR error = %v", err)
	}

	// Custom prefix accepts matching URL without requiring head_oid.
	var withPrefix Settings
	if err := withPrefix.SetPrefixes([]string{"https://code.example.com/"}); err != nil {
		t.Fatal(err)
	}
	a = assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: customURL}
	if err := withPrefix.ValidateCriterionPR(&a, false, nil); err != nil {
		t.Fatalf("matching custom prefix rejected: %v", err)
	}

	// Non-matching host still fails.
	a = assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://other.example.com/data/project/merge_requests/571"}
	if err := withPrefix.ValidateCriterionPR(&a, false, nil); err == nil {
		t.Fatal("non-matching host succeeded, want error")
	}

	// Standard GitHub PR still requires head_oid when unobserved.
	a = assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/example/demo/pull/12"}
	if err := withPrefix.ValidateCriterionPR(&a, true, nil); err == nil || !strings.Contains(err.Error(), "head_oid required") {
		t.Fatalf("unobserved GitHub PR error = %v, want head_oid required", err)
	}
}

func TestSettingsSetters(t *testing.T) {
	ctx := context.Background()
	h := &memHost{}

	summary, _, apply, err := SetRequireDeliveryPR(ctx, json.RawMessage(`false`), h)
	if err != nil || summary != "" || apply == nil {
		t.Fatalf("SetRequireDeliveryPR(false): summary=%q err=%v", summary, err)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatal(err)
	}
	if h.s.RequireDeliveryPR() {
		t.Fatal("RequireDeliveryPR still true after apply")
	}

	summary, _, apply, err = SetPRURLPrefixes(ctx, json.RawMessage(`["https://code.example.com"]`), h)
	if err != nil || summary != "" || apply == nil {
		t.Fatalf("SetPRURLPrefixes: summary=%q err=%v", summary, err)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.s.Prefixes(), []string{"https://code.example.com/"}) {
		t.Fatalf("Prefixes() = %v, want [https://code.example.com/]", h.s.Prefixes())
	}

	if _, _, _, err := SetPRURLPrefixes(ctx, json.RawMessage(`["javascript:alert(1)"]`), h); err == nil {
		t.Fatal("invalid prefix succeeded, want error")
	}
}

func TestResolveDeliveryPR(t *testing.T) {
	customURL := "https://code.example.com/data/project/merge_requests/571"
	same := func(a, b string) bool { return a == b }

	var empty Settings
	if _, err := empty.ResolveDeliveryPR(customURL, "", nil, true, same, nil); err == nil {
		t.Fatal("default ResolveDeliveryPR succeeded for unbound non-GitHub MR, want error")
	}

	var withPrefix Settings
	if err := withPrefix.SetPrefixes([]string{"https://code.example.com/"}); err != nil {
		t.Fatal(err)
	}
	got, err := withPrefix.ResolveDeliveryPR(customURL, "", nil, true, same, nil)
	if err != nil || got != customURL {
		t.Fatalf("ResolveDeliveryPR with matching prefix = (%q, %v), want (%q, nil)", got, err, customURL)
	}
	customReviewURL := "https://code.example.com/team/app/reviews/12"
	if got, err := withPrefix.ResolveDeliveryPR(customReviewURL, "", nil, true, same, nil); err != nil || got != customReviewURL {
		t.Fatalf("ResolveDeliveryPR with custom review URL = (%q, %v), want (%q, nil)", got, err, customReviewURL)
	}
	for _, bad := range []string{
		"https://other.example.com/data/project/merge_requests/571",
		"https://code.example.com/data/project/merge_requests/571?token=secret",
		"https://code.example.com/data/project/merge_requests/571#frag",
		"https://code.example.com/data/project/%2e%2e/other/merge_requests/571",
		"https://code.example.com/" + strings.Repeat("a", 2050),
	} {
		if _, err := withPrefix.ResolveDeliveryPR(bad, "", nil, true, same, nil); err == nil {
			t.Errorf("ResolveDeliveryPR(%q) succeeded, want error", bad)
		}
	}
}
