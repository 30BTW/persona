package briefing

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestBriefingPlanRapidProperties(t *testing.T) {
	prog := Program()
	rapid.Check(t, func(rt *rapid.T) {
		at := time.Date(
			2026,
			time.Month(1+rapid.IntRange(0, 11).Draw(rt, "month")),
			1+rapid.IntRange(0, 27).Draw(rt, "day"),
			rapid.IntRange(0, 23).Draw(rt, "hour"),
			rapid.IntRange(0, 59).Draw(rt, "minute"),
			rapid.IntRange(0, 59).Draw(rt, "second"),
			rapid.IntRange(0, 999999999).Draw(rt, "nanosecond"),
			time.UTC,
		)
		facts := snapshot{
			At:              at,
			Report:          rapid.Bool().Draw(rt, "report"),
			Truncated:       rapid.Bool().Draw(rt, "truncated"),
			WaitingUnknown:  rapid.Bool().Draw(rt, "waiting_unknown"),
			Incomplete:      rapid.Bool().Draw(rt, "incomplete"),
			Waiting:         rapid.IntRange(0, 40).Draw(rt, "waiting"),
			Failed:          rapid.IntRange(0, 40).Draw(rt, "failed"),
			Done:            rapid.IntRange(0, 40).Draw(rt, "done"),
			Accept:          rapid.IntRange(0, 40).Draw(rt, "accept"),
			Later:           rapid.IntRange(0, 40).Draw(rt, "later"),
			Topics:          rapid.IntRange(0, 40).Draw(rt, "topics"),
			Progress:        rapid.IntRange(0, 40).Draw(rt, "progress"),
			Decisions:       rapid.IntRange(0, 40).Draw(rt, "decisions"),
			Followups:       rapid.IntRange(0, 40).Draw(rt, "followups"),
			Changes:         rapid.IntRange(0, 40).Draw(rt, "changes"),
			Captures:        rapid.IntRange(0, 40).Draw(rt, "captures"),
			Suggestions:     rapid.IntRange(0, 40).Draw(rt, "suggestions"),
			Contributions:   rapid.IntRange(0, 40).Draw(rt, "contributions"),
			Day:             rapid.Bool().Draw(rt, "day"),
			Activity:        rapid.Bool().Draw(rt, "activity"),
			Confirmations:   rapid.Bool().Draw(rt, "confirmations"),
			LeaderUpdate:    rapid.Bool().Draw(rt, "leader_update"),
			DirectionUpdate: rapid.Bool().Draw(rt, "direction_update"),
			UndatedDisable:  rapid.Bool().Draw(rt, "undated_disable"),
		}
		switch rapid.IntRange(0, 6).Draw(rt, "disable_mode") {
		case 0:
			facts.DisabledAt = nil
		case 1:
			ts := at.Add(-12 * time.Hour)
			facts.DisabledAt = &ts
		case 2:
			ts := at.Add(-12*time.Hour - time.Nanosecond)
			facts.DisabledAt = &ts
		case 3:
			ts := at.Add(-12*time.Hour + time.Nanosecond)
			facts.DisabledAt = &ts
		case 4:
			ts := at.Add(-13 * time.Hour)
			facts.DisabledAt = &ts
		case 5:
			ts := at.Add(time.Hour)
			facts.DisabledAt = &ts
		default:
			ts := at.Add(-time.Duration(rapid.IntRange(0, 48).Draw(rt, "disable_hours")) * time.Hour)
			facts.DisabledAt = &ts
		}

		got := prepare(facts)
		want := oraclePlan(facts)
		if !planEqual(got, want) {
			rt.Fatalf("plan = %+v, oracle = %+v (facts %+v)", got, want, facts)
		}
		if !hostAcceptsPlan(facts, facts.Report, facts.Truncated, got) {
			rt.Fatalf("host rejected plan %+v (facts %+v)", got, facts)
		}

		raw, err := json.Marshal(facts)
		if err != nil {
			rt.Fatalf("marshal snapshot: %v", err)
		}
		decoded, err := decodeSnapshot(bytes.NewReader(raw))
		if err != nil {
			rt.Fatalf("decode snapshot: %v (%s)", err, raw)
		}
		if !decoded.At.Equal(facts.At) || (decoded.DisabledAt == nil) != (facts.DisabledAt == nil) ||
			(decoded.DisabledAt != nil && !decoded.DisabledAt.Equal(*facts.DisabledAt)) {
			rt.Fatalf("timestamp round-trip mismatch: got %+v want %+v", decoded, facts)
		}
		if !planEqual(prepare(decoded), got) {
			rt.Fatalf("decoded plan = %+v, want %+v", prepare(decoded), got)
		}

		rec := newPrepareRecorder()
		prog.HTTP.ServeHTTP(rec, prepareRequest(string(raw)))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			rt.Fatalf("HTTP status=%d body=%q", rec.Code, rec.Body.String())
		}
		var httpPlan plan
		if err := json.Unmarshal(rec.Body.Bytes(), &httpPlan); err != nil {
			rt.Fatalf("decode HTTP plan: %v", err)
		}
		if !planEqual(httpPlan, got) {
			rt.Fatalf("HTTP plan %+v != direct plan %+v", httpPlan, got)
		}
	})
}
