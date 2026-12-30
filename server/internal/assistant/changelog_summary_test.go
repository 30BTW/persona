//go:build !assistant_shard || assistant_tools_prompts

package assistant

import (
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/changelogwire"
)

const changelogModelReply = `{"highlights":[{"title":"New view","description":"Find your settings faster.","pr_number":12}]}`

func TestChangelogSummaryModelLanguages(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			f := newFakeHub()
			f.replies = []string{"Here are the highlights.\n```json\n" + changelogModelReply + "\n```\nReady to show."}
			s := newTestService(t, f)
			if err := s.store().PutSetting(t.Context(), standing.CommunicationKey, true); err != nil {
				t.Fatal(err)
			}
			draft, err := s.summarizeChangelog(t.Context(), assistantwire.ChangelogSummaryInput{
				Locale:  locale,
				Changes: []assistantwire.ChangelogSummaryChange{{Kind: changelogwire.Feature, Title: "Find settings faster", PRNumber: 12}},
				Settings: []assistantwire.ChangelogSummarySetting{
					{Key: assistantwire.OrchestrationPolicySettingKey, Description: "Choose how independently the assistant works", SettingsPath: "/settings/automation#orchestration-policy"},
					{Key: assistantwire.AgentCommunicationSettingKey, Description: "Allow confirmed communication grants", SettingsPath: "/settings/safety#outbound-messages"},
				},
			})
			if err != nil || len(draft.Highlights) != 1 || draft.Highlights[0].PRNumber != 12 {
				t.Fatalf("summary = %+v, err = %v", draft, err)
			}
			calls := f.modelCalls()
			if len(calls) != 1 {
				t.Fatalf("model calls = %d", len(calls))
			}
			var input assistantwire.ChangelogSummaryInput
			if err := json.Unmarshal([]byte(calls[0].User), &input); err != nil || input.Locale != locale || len(input.Settings) != 2 {
				t.Fatalf("model input = %+v, err = %v", input, err)
			}
			if len(input.Changes) != 1 || input.Changes[0].Kind != changelogwire.Feature {
				t.Fatalf("model input lost its change kind: %s", calls[0].User)
			}
			if a, b := input.Settings[0].Enabled, input.Settings[1].Enabled; a != changelogwire.SettingStateDisabled || b != changelogwire.SettingStateEnabled {
				t.Fatalf("current setting values are missing: %s", calls[0].User)
			}
			golden(t, "changelog_summary.system."+locale, calls[0].System)
		})
	}
}

func TestChangelogSummaryUnavailableModel(t *testing.T) {
	f := newFakeHub()
	f.ownModels = true
	s := newTestService(t, f)
	if _, err := s.summarizeChangelog(t.Context(), assistantwire.ChangelogSummaryInput{}); !ai.IsNotConfigured(err) {
		t.Fatalf("unconfigured model error = %v", err)
	}
}

func TestChangelogSummaryRejectsInvalidJSON(t *testing.T) {
	for name, reply := range map[string]string{
		"no object":      "No highlights available.",
		"unterminated":   "```json\n" + `{"highlights":[{"title":"View` + "\n```",
		"invalid syntax": `{"highlights":[,]}`,
		"wrong type":     `{"highlights":[{"title":"New view","description":false}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeHub()
			f.replies = []string{reply}
			s := newTestService(t, f)
			draft, err := s.summarizeChangelog(t.Context(), assistantwire.ChangelogSummaryInput{})
			if err == nil || len(draft.Highlights) != 0 || len(f.modelCalls()) != 1 {
				t.Fatalf("draft = %+v, error = %v, calls = %d", draft, err, len(f.modelCalls()))
			}
		})
	}
}

func TestChangelogSummaryRetriesTruncatedJSON(t *testing.T) {
	const partial = `{"highlights":[{"title":"New`
	for _, tc := range []struct {
		name, reply, stop string
	}{
		{"recovered", changelogModelReply, "end_turn"},
		{"still truncated", partial, "max_tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub()
			f.replies = []string{partial, tc.reply}
			f.answers = []fakeAnswer{{stop: "max_tokens"}, {stop: tc.stop}}
			s := newTestService(t, f)
			draft, err := s.summarizeChangelog(t.Context(), assistantwire.ChangelogSummaryInput{})
			if calls := len(f.modelCalls()); calls != 2 {
				t.Fatalf("calls = %d, want 2, error = %v", calls, err)
			}
			if tc.stop == "max_tokens" {
				if !errors.Is(err, ai.ErrTruncated) || !strings.Contains(err.Error(), "max_tokens 4800") || len(draft.Highlights) != 0 {
					t.Fatalf("draft = %+v, error = %v, want ErrTruncated after doubled budget", draft, err)
				}
				return
			}
			if err != nil || len(draft.Highlights) != 1 || draft.Highlights[0].PRNumber != 12 {
				t.Fatalf("draft after retry = %+v, error = %v", draft, err)
			}
		})
	}
}

func TestChangelogManagerSettingKeysAreInCatalog(t *testing.T) {
	s := newTestService(t, newFakeHub())
	catalog := s.ownSettings(t.Context())
	for _, key := range []string{assistantwire.OrchestrationPolicySettingKey, assistantwire.AgentCommunicationSettingKey, assistantwire.StandingAuthSettingKey} {
		if !slices.ContainsFunc(catalog, func(setting ownSetting) bool { return setting.Key == key }) {
			t.Errorf("changelog key %q is absent from the manager's settings catalog", key)
		}
	}
}
