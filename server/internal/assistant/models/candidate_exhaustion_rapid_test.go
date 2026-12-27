package models

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/usagesource"
)

const spentPoolSource = "extension:example-usage/pool"

type quietDevicesHub struct{}

func (quietDevicesHub) Call(context.Context, string, any, any) error { return nil }
func (quietDevicesHub) Notify(string, any) error                     { return nil }

// poolReading is one account row of a generated usage answer, with what the test itself knows of it: the time it
// recovers when the reading proves it used up, else the zero time.
type poolReading struct {
	account  usagesource.ExtensionAccount
	recovers time.Time
}

// drawPoolReading draws a reading of provider. kind says what it is by construction; the limits (out of date after
// 6 hours, no longer listed after 3 days) are the documented ones, approached to 5 minutes so that a slow run agrees.
func drawPoolReading(t *rapid.T, kind, provider string, now time.Time) poolReading {
	in := func(low, high time.Duration) time.Time {
		minutes := rapid.IntRange(int(low/time.Minute), int(high/time.Minute)).Draw(t, "minutes")
		return now.Add(time.Duration(minutes) * time.Minute)
	}
	const margin, stale, gone = 5 * time.Minute, 6 * time.Hour, 72 * time.Hour
	window := func(label string, length time.Duration, used float64) usagesource.ExtensionWindow {
		reset := in(margin, length-margin)
		return usagesource.ExtensionWindow{Label: label, UsedPercent: &used, ResetsAt: &reset}
	}
	below := rapid.Float64Range(0, 99.9)
	full := rapid.SampledFrom([]float64{100, 100.5, 250})
	short, long := window("5h", 5*time.Hour, below.Draw(t, "short")), window("7d", 7*24*time.Hour, below.Draw(t, "long"))
	// spend uses up one of the two windows, or both, and tells when the account has quota again.
	spend := func() time.Time {
		var until time.Time
		which := rapid.SampledFrom([]string{"short", "long", "both"}).Draw(t, "spent")
		for _, w := range []struct {
			name   string
			window *usagesource.ExtensionWindow
		}{{"short", &short}, {"long", &long}} {
			if which == w.name || which == "both" {
				used := full.Draw(t, "used")
				w.window.UsedPercent = &used
				if w.window.ResetsAt.After(until) {
					until = *w.window.ResetsAt
				}
			}
		}
		return until
	}
	sampled := in(-stale+margin, 0)
	out := poolReading{account: usagesource.ExtensionAccount{
		ID: rapid.SampledFrom([]string{"", "a", "b", "c", "d"}).Draw(t, "id"), Provider: provider, SampledAt: &sampled}}
	switch kind {
	case "spent":
		out.recovers = spend()
	case "room":
	case "stale":
		spend()
		sampled = in(-gone+margin, -stale-margin)
	case "gone":
		spend()
		sampled = in(-30*24*time.Hour, -gone-margin)
	case "unread":
		// Nothing says when it recovers: no window, a used-up one without a reset, or one whose reset has passed.
		switch rapid.SampledFrom([]string{"none", "no reset", "reset passed"}).Draw(t, "unread") {
		case "none":
			out.account.Notice = "Not read yet"
			return out
		case "no reset":
			spend()
			short.ResetsAt, long.ResetsAt = nil, nil
		case "reset passed":
			spend()
			passed := in(-24*time.Hour, -margin)
			short.ResetsAt, long.ResetsAt = &passed, &passed
		}
	default:
		t.Fatalf("unknown kind %q", kind)
	}
	out.account.Windows = rapid.Permutation([]usagesource.ExtensionWindow{short, long}).Draw(t, "windows")
	return out
}

// polledUsage gives the real devices once they have read one extension answer with accounts.
func polledUsage(t *rapid.T, accounts []usagesource.ExtensionAccount) (*devices.Devices, func()) {
	// A row of its own provider shows that the answer was read, also when every other row is left out.
	const marker = "marker"
	accounts = append(accounts, usagesource.ExtensionAccount{Provider: marker, Notice: "read"})
	answer, err := json.Marshal(usagesource.ExtensionAnswer{Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	source := devices.NewDirectUsageSource("example-usage", "pool", "Pool", time.Now())
	d := devices.New(devices.Options{
		Hub:                quietDevicesHub{},
		DirectUsageSources: func() []devices.DirectUsageSource { return []devices.DirectUsageSource{source} },
		DirectUsageQuery:   func(context.Context, devices.DirectUsageSource) (json.RawMessage, error) { return answer, nil },
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = d.Run(ctx) }()
	stop := func() { cancel(); <-done }
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); <-tick.C {
		for _, a := range d.UsageAccounts(ctx) {
			if a.Provider == marker {
				return d, stop
			}
		}
	}
	stop()
	t.Fatal("the extension's answer was not read")
	return nil, nil
}

// A bound extension pool is used up exactly while every account of its provider has a fresh, used-up reading, and then
// until the first of them recovers. Each subtest mixes used-up accounts with at least one account of its own kind, so
// that every reason to let a task start is generated on every run.
func TestExtensionPoolExhaustionProperty(t *testing.T) {
	s, f := pickerServiceL2(t, nil)
	if err := s.host.Store().PutSetting(t.Context(), "assistant.admission", assistantwire.AdmissionSettings{LauncherGroups: []LauncherGroup{{
		Name: "pool", Launchers: []string{"pooled"}, Cap: 1,
		QuotaPool: &GatewayQuotaPool{Source: spentPoolSource, Provider: "claude"},
	}}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		kinds []string // the kinds that keep the pool from being used up; none: every account is used up
	}{
		{name: "every account used up"},
		{"an account with room", []string{"room"}},
		{"an account out of date", []string{"stale"}},
		{"an account no longer listed", []string{"gone"}},
		{"an account without a reading", []string{"unread"}},
		{"a mix", []string{"room", "stale", "gone", "unread"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rapid.Check(t, func(t *rapid.T) {
				now := time.Now().UTC().Truncate(time.Second)
				var rows []poolReading
				for range rapid.IntRange(1, 4).Draw(t, "spent accounts") {
					rows = append(rows, drawPoolReading(t, "spent", "claude", now))
				}
				if len(tc.kinds) > 0 {
					for range rapid.IntRange(1, 2).Draw(t, "other accounts") {
						rows = append(rows, drawPoolReading(t, rapid.SampledFrom(tc.kinds).Draw(t, "kind"), "claude", now))
					}
				}
				for range rapid.IntRange(0, 2).Draw(t, "repeated accounts") {
					rows = append(rows, rapid.SampledFrom(rows).Draw(t, "repeated"))
				}
				// The rule: one account not proved used up frees the pool; else the first recovery ends the wait.
				var want time.Time
				proved := true
				for _, r := range rows {
					proved = proved && !r.recovers.IsZero()
					if want.IsZero() || r.recovers.Before(want) {
						want = r.recovers
					}
				}
				if !proved {
					want = time.Time{}
				}
				// Accounts of another provider never count, whatever they say.
				for range rapid.IntRange(0, 2).Draw(t, "foreign accounts") {
					kind := rapid.SampledFrom([]string{"spent", "room", "stale", "gone", "unread"}).Draw(t, "foreign kind")
					rows = append(rows, drawPoolReading(t, kind, "codex", now))
				}
				var accounts []usagesource.ExtensionAccount
				for _, r := range rapid.Permutation(rows).Draw(t, "order") {
					accounts = append(accounts, r.account)
				}
				d, stop := polledUsage(t, accounts)
				defer stop()
				f.setDevsT5(d)
				policy := rapid.SampledFrom([]string{CandidatePolicyPace, CandidatePolicyOrdered}).Draw(t, "policy")
				h := s.CandidateHeadroomAtFor(context.Background(), d.UsageAccounts(context.Background()), "server", "pooled", "", time.Now(), policy)
				if !h.exhaustedUntil.Equal(want) {
					t.Fatalf("used up until %v, want %v", h.exhaustedUntil, want)
				}
			})
		})
	}
}
