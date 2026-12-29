package updateprogram

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

func TestNoteBehindDoesNotSuggestUpdateURLForBeta(t *testing.T) {
	const betaURL = "https://github.com/nwverse/persona/releases/download/beta-channel"
	var lines []string
	var c coordinator
	c.hub = HubPorts{
		Version: func() string { return "0.29.0-beta.1" },
		Build: func() update.Build {
			return update.Make("0.29.0-beta.1", update.Release, "202612281652", OfficialReleaseUpdateURL)
		},
		Logf: func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) },
	}
	src := Source{URL: betaURL, From: UpdateFromBuild}
	manifest := &update.Manifest{Version: "0.25.0-beta.3", Build: 202612221701, Channel: update.ChannelBeta}

	c.noteBehind(src, manifest)
	c.noteBehind(src, manifest) // deduplicated per (source, build)
	if len(lines) != 1 {
		t.Fatalf("logged %d times, want 1: %v", len(lines), lines)
	}
	line := lines[0]
	for _, want := range []string{betaURL, "(built in)", "0.25.0-beta.3", "0.29.0-beta.1", "beta-channel pointer"} {
		if !strings.Contains(line, want) {
			t.Errorf("beta behind log missing %q: %s", want, line)
		}
	}
	if strings.Contains(line, "hub.json update.url") {
		t.Errorf("beta behind log must not suggest hub.json update.url: %s", line)
	}

	// Stable feeds keep suggesting hub.json update.url.
	stableURL := "https://mirror.example.com/dl"
	stable := &update.Manifest{Version: "0.25.0", Build: 202612220807, Channel: update.ChannelStable}
	c.noteBehind(Source{URL: stableURL, From: UpdateFromBuild}, stable)
	if len(lines) != 2 || !strings.Contains(lines[1], "hub.json update.url sets another") {
		t.Fatalf("stable behind log = %v, want hub.json update.url suggestion", lines)
	}
}

func TestBuildStatusViewBetaCustomSourceUsesBetaReason(t *testing.T) {
	baseInput := func(lang i18n.Lang, selfUpdates bool, whyNot string) ViewInput {
		return ViewInput{
			Lang:                  lang,
			Version:               "0.29.0-beta.1",
			Build:                 update.Make("0.29.0-beta.1", update.Release, "202612281652", "https://mirror.example.com/dl"),
			SelfUpdates:           selfUpdates,
			Source:                Source{URL: "https://mirror.example.com/dl", From: UpdateFromConfig},
			Settings:              Settings{Source: update.ChannelBeta},
			Confirmed:             true,
			State:                 "idle",
			Layers:                func() *assistantwire.RedactedUpdateLayers { return nil },
			DevelopmentAvailable:  func() bool { return false },
			DevelopmentWhy:        func() string { return "" },
			BackupConfig:          func() update.DevelopmentBackupConfig { return update.DevelopmentBackupConfig{} },
			DevelopmentQuiesceErr: func(update.DevelopmentBackupConfig) error { return nil },
			ConfirmClientCompat:   func() string { return "" },
			BetaSource:            func() (Source, error) { return Source{}, errors.New("custom update.url has no beta feed") },
			WhyNot:                func() string { return whyNot },
			Text:                  func(name string, args ...i18n.Args) string { return updateText(lang, name, args...) },
		}
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			view := BuildStatusView(baseInput(lang, true, "why_no_source_fallback"))
			if view.CanUpdate || view.Auto {
				t.Fatalf("CanUpdate=%v Auto=%v, want false", view.CanUpdate, view.Auto)
			}
			want := updateText(lang, "err_beta_channel")
			if view.Why != want {
				t.Fatalf("Why = %q, want %q", view.Why, want)
			}
			if strings.Contains(view.Why, "update.url") {
				t.Errorf("Why unexpectedly suggests update.url: %q", view.Why)
			}
		})
	}

	// Non-self-updating builds (for example dev) keep their own WhyNot reason.
	devView := BuildStatusView(baseInput(i18n.En, false, "Development build (dev)"))
	if devView.Why != "Development build (dev)" {
		t.Fatalf("dev Why = %q, want Development build (dev)", devView.Why)
	}
}
