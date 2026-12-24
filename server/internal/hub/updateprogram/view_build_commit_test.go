package updateprogram

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/update"
)

func TestBuildStatusViewCurrentCommitAt(t *testing.T) {
	const (
		version     = "web-dev-aaaaaaaaaaaa-202611251445"
		buildNumber = int64(202611251445)
	)
	installed := time.Date(2026, 11, 26, 9, 10, 11, 0, time.UTC)
	for _, tc := range []struct{ name, commitTime, want string }{
		{name: "Git commit time", commitTime: "2026-11-25T14:45:00+08:00", want: "2026-11-25T14:45:00+08:00"},
		{name: "not injected", want: ""},
		{name: "invalid", commitTime: "not-a-time", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ViewInput{
				Version:     version,
				Build:       update.Build{Number: buildNumber, CommitTime: tc.commitTime},
				SelfUpdates: true,
				Settings: Settings{History: []HistoryRecord{{
					Result: "updated", ToVersion: version, ToBuild: buildNumber, Ended: installed,
				}}},
				Layers:                func() *assistantwire.RedactedUpdateLayers { return nil },
				DevelopmentAvailable:  func() bool { return true },
				DevelopmentWhy:        func() string { return "" },
				BackupConfig:          func() update.DevelopmentBackupConfig { return update.DevelopmentBackupConfig{} },
				DevelopmentQuiesceErr: func(update.DevelopmentBackupConfig) error { return nil },
				ConfirmClientCompat:   func() string { return "" },
			}
			got := BuildStatusView(in)
			if got.Development == nil {
				t.Fatal("BuildStatusView returned no development section")
			}
			if got.Development.CurrentCommitAt != tc.want {
				t.Errorf("CurrentCommitAt = %q, want %q", got.Development.CurrentCommitAt, tc.want)
			}
			if wantInstalled := installed.Format(time.RFC3339); got.Development.CurrentUpdatedAt != wantInstalled {
				t.Errorf("CurrentUpdatedAt = %q, want unchanged installation time %q", got.Development.CurrentUpdatedAt, wantInstalled)
			}
		})
	}
}

func TestPublicUpdateViewCurrentCommitAt(t *testing.T) {
	const installedAt = "2026-11-26T09:10:11Z"
	for _, tc := range []struct{ name, commitAt, want string }{
		{name: "valid", commitAt: "2026-11-25T14:45:00+08:00", want: "2026-11-25T14:45:00+08:00"},
		{name: "empty", want: ""},
		{name: "invalid", commitAt: "not-a-time", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PublicUpdateView(StatusView{
				Version: "web-dev-aaaaaaaaaaaa-202611251445", Channel: update.Release, Source: "web-dev", State: "idle",
				Development: &DevelopmentView{
					Configured: true, Branch: "main", CurrentCommit: strings.Repeat("a", 40),
					CurrentCommitAt: tc.commitAt, CurrentUpdatedAt: installedAt,
				},
			}, "")
			if got.Development == nil {
				t.Fatal("PublicUpdateView returned no development section")
			}
			if got.Development.CurrentCommitAt != tc.want {
				t.Errorf("CurrentCommitAt = %q, want %q", got.Development.CurrentCommitAt, tc.want)
			}
			if got.Development.CurrentUpdatedAt != installedAt {
				t.Errorf("CurrentUpdatedAt = %q, want %q", got.Development.CurrentUpdatedAt, installedAt)
			}
			raw, err := json.Marshal(got.Development)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"current_commit_at"`) != (tc.want != "") {
				t.Errorf("development JSON = %s, current_commit_at presence does not match %q", raw, tc.want)
			}
		})
	}
}
