package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

// profileTools calls s's tools with approval as the owner's (nil: none); asked is what reached the other ports.
func profileTools(s *Component, approval func(tool string) (*ToolApproval, error)) (call platformtest.ToolCaller, asked *[]string) {
	asked = &[]string{}
	note := func(what, machine, self string, args json.RawMessage) (string, error) {
		*asked = append(*asked, fmt.Sprintf("%s %s %s %s", what, machine, self, args))
		return "asked", nil
	}
	return platformtest.RegisterTools(NewToolModule(s, ToolPorts{
		Approval: func(_ context.Context, _, _, tool string, _ json.RawMessage) (*ToolApproval, error) {
			*asked = append(*asked, "approval "+tool)
			return approval(tool)
		},
		Capture: func(_ context.Context, machine, self string, args json.RawMessage) (string, error) {
			return note("capture", machine, self, args)
		},
		Remove: func(_ context.Context, machine, self, tool string, args json.RawMessage) (string, error) {
			return note(tool, machine, self, args)
		},
		ImportLauncher: func(_ context.Context, machine, self string, args json.RawMessage) (string, error) {
			return note("import", machine, self, args)
		},
		AssistantMachine: func(context.Context) string { return "server" },
		WithDevices:      func(ctx context.Context) context.Context { return ctx },
	})), asked
}

func ordinary(string) (*ToolApproval, error) { return nil, nil }

func TestToolsThatAskOnASettingsCard(t *testing.T) {
	s, _, _ := modelServiceM8(t)
	call, asked := profileTools(s, ordinary)
	for _, name := range []string{"model_profile_capture", "model_profile_deactivate", "model_profile_clear", "launcher_import"} {
		if text, err := call(t.Context(), "m", "s", name, `{}`); err != nil || text != "asked" {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
	if want := []string{"capture m s {}", "model_profile_deactivate m s {}", "model_profile_clear m s {}", "import m s {}"}; !slices.Equal(*asked, want) {
		t.Fatalf("asked %q, want %q", *asked, want)
	}
}

func TestProfileToolsReadAndSwitch(t *testing.T) {
	s, _, st := modelServiceM8(t)
	if err := st.PutSetting(t.Context(), ModelProfilesKey, ModelProfiles{Revision: 1, Profiles: []ModelProfile{{ID: "daily", Name: "Daily"}, {ID: "economy", Name: "Economy"}}}); err != nil {
		t.Fatal(err)
	}
	call, asked := profileTools(s, ordinary)
	list, err := call(t.Context(), "", "s", "model_profiles_list", `{}`)
	if err != nil || !strings.Contains(list, `"id":"daily"`) || !strings.Contains(list, `"id":"economy"`) || !strings.Contains(list, `"active":""`) {
		t.Fatalf("%s %v", list, err)
	}
	if one, err := call(t.Context(), "", "s", "model_profile_get", `{"id":"economy"}`); err != nil || strings.Contains(one, "daily") || !strings.Contains(list, one) {
		t.Fatalf("get is not the list's profile: %s %v", one, err)
	}
	if _, err := call(t.Context(), "", "s", "model_profile_get", `{"id":"gone"}`); !errors.Is(err, ErrModelProfileNotFound) {
		t.Fatal(err)
	}
	if len(*asked) != 0 {
		t.Fatalf("a read took an approval: %q", *asked)
	}
	if text, err := call(t.Context(), "", "s", "model_profile_switch", `{"id":"daily"}`); err != nil || !strings.Contains(text, `"active":"daily"`) {
		t.Fatalf("%s %v", text, err)
	}
	if !slices.Equal(*asked, []string{"approval model_profile_switch"}) {
		t.Fatalf("asked %q", *asked)
	}
}

// Every outcome of an approved change is recorded: refused before the write, saved, and never as saved when it was not.
func TestAnApprovedProfileChangeRecordsItsOutcome(t *testing.T) {
	s, _, st := modelServiceM8(t)
	if err := st.PutSetting(t.Context(), ModelProfilesKey, ModelProfiles{Revision: 1, Profiles: []ModelProfile{{ID: "daily", Name: "Daily"}}}); err != nil {
		t.Fatal(err)
	}
	var outcomes []string
	approved := &ToolApproval{Finish: func(_ context.Context, text string, written bool, err error) (string, error) {
		outcomes = append(outcomes, fmt.Sprintf("written %v, failed %v", written, err != nil))
		return "recorded " + text, err
	}}
	call, _ := profileTools(s, func(string) (*ToolApproval, error) { return approved, nil })
	if _, err := call(t.Context(), "m", "s", "model_profile_switch", `{}`); err == nil || err.Error() != "id is required; use model_profiles_list" {
		t.Fatal(err)
	}
	approved.Revision = new(int64) // not the catalogue's: it changed after the owner saw the card
	if _, err := call(t.Context(), "m", "s", "model_profile_switch", `{"id":"daily"}`); err == nil {
		t.Fatal("a stale approval switched the profile")
	}
	seen, err := s.PrepareModelProfileSwitch(t.Context(), "daily")
	if err != nil {
		t.Fatal(err)
	}
	approved.Revision, approved.Display, approved.Digest = &seen.Revision, seen.Display, seen.Digest()
	if text, err := call(t.Context(), "m", "s", "model_profile_switch", `{"id":"daily"}`); err != nil || !strings.HasPrefix(text, "recorded {") || !strings.Contains(text, `"active":"daily"`) {
		t.Fatalf("%s %v", text, err)
	}
	if want := []string{"written false, failed true", "written false, failed true", "written true, failed false"}; !slices.Equal(outcomes, want) {
		t.Fatalf("outcomes %q, want %q", outcomes, want)
	}
	refused := errors.New("the batch stopped")
	call, _ = profileTools(s, func(string) (*ToolApproval, error) { return nil, refused })
	before := st.Puts()
	if _, err := call(t.Context(), "m", "s", "model_profile_rollback", `{}`); err != refused || st.Puts() != before {
		t.Fatalf("%v, %d writes", err, st.Puts()-before)
	}
}
