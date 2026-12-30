package urgentcall

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

// oldEvaluateOncallMainline is the mainline evaluator (source-id gate) copied as the differential oracle. Only the
// source test differs from the marker gate in EvaluateOncall; every condition, order and skip reason is identical.
func oldEvaluateOncallMainline(
	set CallSettings,
	in assistantwire.UrgentCallOncallInput,
	presence assistantwire.UrgentCallPresence,
	recentCalls []db.UrgentCall,
	now time.Time,
	loc *time.Location,
) (bool, string) {
	if !set.Enabled {
		return false, SkipOff
	}
	trig := set.OncallTrigger()
	if !trig.Enabled {
		return false, SkipTriggerOff
	}
	if in.Handled || presence.ItemHandled {
		return false, SkipAlreadyHandled
	}
	if !strings.EqualFold(strings.TrimSpace(in.Source), "larkcli") {
		return false, SkipNoRule
	}
	if ok, reason := trustedSourceAllowed(trig, in.SenderApp, in.Chat); !ok {
		return false, reason
	}
	if in.SentAt.IsZero() || now.Sub(in.SentAt) > maxOncallCardAge {
		return false, SkipStale
	}
	if !severityAllowed(in.Severity, trig.MinSeverity) {
		return false, SkipSeverityFiltered
	}
	if !in.Assigned && !in.Mentioned {
		return false, SkipNotAddressed
	}
	if presence.DesktopActive {
		return false, SkipAtComputer
	}
	if presence.InMeeting {
		return false, SkipInMeeting
	}
	if loc == nil {
		loc = time.UTC
	}
	if set.Quiet.InQuiet(now.In(loc)) {
		if !(in.Severity == connectorwire.OncallSeverityP0 && set.OncallP0BreakQuiet) {
			return false, SkipQuiet
		}
	}
	matter := "oncall:" + in.ItemKey
	for _, c := range recentCalls {
		if c.Why != WhyTest && c.Matter == matter && c.State != CallFailed {
			return false, SkipAlreadyCalled
		}
	}
	localNow := now.In(loc)
	dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	var todays []db.UrgentCall
	for _, c := range recentCalls {
		if !c.CreatedAt.Before(dayStart) {
			todays = append(todays, c)
		}
	}
	if countedMatters(todays) >= set.DailyCap {
		return false, SkipCap
	}
	for _, c := range recentCalls {
		if urgentCounted(c) && now.Sub(c.CreatedAt) < urgentSpacing {
			return false, SkipSpacing
		}
	}
	return true, ""
}

// The marker gate reproduces the mainline source-id decision over random source/severity/assignment/handled fields
// for the sources the host stamps today (trusted iff larkcli).
func TestOncallMarkerGateDifferential(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		source := rapid.SampledFrom([]string{"larkcli", "lark", "larkx", "github", "example", "example-successor"}).Draw(rt, "source")
		severity := rapid.SampledFrom([]connectorwire.OncallSeverity{
			connectorwire.OncallSeverityP0, connectorwire.OncallSeverityP1, connectorwire.OncallSeverity("P2"),
		}).Draw(rt, "severity")
		assigned := rapid.Bool().Draw(rt, "assigned")
		handled := rapid.Bool().Draw(rt, "handled")
		trusted := source == "larkcli"

		loc := time.FixedZone("SGT", 8*3600)
		now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
		set := defaultSettings()
		set.Enabled = true
		set.DailyCap = 100
		set.Triggers = map[assistantwire.UrgentCallTriggerID]assistantwire.UrgentCallTriggerConfig{
			assistantwire.UrgentTriggerOncall: {
				Enabled:           true,
				PushWindowMinutes: 3,
				MinSeverity:       connectorwire.OncallSeverityP1,
				TrustedSenders:    []string{"cli_example_oncall"},
			},
		}
		in := assistantwire.UrgentCallOncallInput{
			ItemKey:   "oncall-diff",
			Source:    source,
			Trusted:   trusted,
			SenderApp: "cli_example_oncall",
			Chat:      "oc_oncall",
			Severity:  severity,
			Assigned:  assigned,
			Mentioned: false,
			Handled:   handled,
			SentAt:    now.Add(-time.Minute),
		}

		gotOK, gotWhy := EvaluateOncall(set, in, assistantwire.UrgentCallPresence{}, nil, now, loc)
		oldOK, oldWhy := oldEvaluateOncallMainline(set, in, assistantwire.UrgentCallPresence{}, nil, now, loc)
		if gotOK != oldOK || gotWhy != oldWhy {
			rt.Fatalf("source=%q trusted=%v severity=%q assigned=%v handled=%v: marker=(%v,%q) mainline=(%v,%q)",
				source, trusted, severity, assigned, handled, gotOK, gotWhy, oldOK, oldWhy)
		}
	})
}
