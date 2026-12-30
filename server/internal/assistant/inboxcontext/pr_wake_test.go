package inboxcontext

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestPRWakeNeedsNewerEvidence(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		name, kind, state, head string
		clean                   bool
		age                     time.Duration
		want                    bool
	}{
		{"changed head", "review_conflict", "open", "b", false, time.Second, true},
		{"merged", DeploymentSkipKind, "merged", "", false, time.Second, true},
		{"closed", "review_conflict", "closed", "a", false, time.Second, true},
		{"resolved", "review_conflict", "open", "a", true, time.Second, true},
		{"mergeability pending", "review_conflict", "open", "a", false, time.Second, false},
		{"local conflict", DeploymentSkipKind, "open", "a", true, time.Second, false},
		{"missing facts", "review_conflict", "", "", false, time.Second, false},
		{"old observation", "review_conflict", "open", "b", false, -time.Second, false},
		{"ordinary comment", "comment", "open", "b", false, time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StalePRWake(t.Context(), nil, tc.kind, "url", "a", at, tc.state, tc.head, tc.clean, at.Add(tc.age)); got != tc.want {
				t.Fatalf("stale = %t, want %t", got, tc.want)
			}
		})
	}
}

type conflictReceipts map[string][]byte

func (r conflictReceipts) Setting(_ context.Context, k string, dst any) (bool, error) {
	raw, ok := r[k]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}
func (r conflictReceipts) PutSetting(_ context.Context, k string, v any) error {
	data, err := json.Marshal(v)
	if err == nil {
		r[k] = data
	}
	return err
}

func TestConflictEpisodeReceipt(t *testing.T) {
	const url = "https://github.com/example/repo/pull/17"
	ctx, at, st := t.Context(), time.Now().UTC(), conflictReceipts{}
	var rows []connector.InboxThing
	publish := func(i int, want bool) {
		t.Helper()
		thing := connector.InboxThing{Kind: "review_conflict", Thread: "original", HeadOID: "head", Last: "head", At: at.Add(time.Duration(i) * time.Second)}
		added, err := PublishSynthetic(ctx, st, url+"\nhead", "new-base", thing, func(row connector.InboxThing) error {
			rows = append(rows, row)
			return nil
		})
		if err != nil || added != want {
			t.Fatalf("observation %d, added %v, err %v", i, added, err)
		}
	}
	resolve := func(i int) {
		t.Helper()
		if err := ObserveClean(ctx, st, url, "head", "old-base", at.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	publish(0, true)
	publish(1, false)
	resolve(2)
	publish(1, false)
	resolve(3)
	publish(4, true)
	resolve(2)
	publish(5, false)
	if rows[0].Last != "head" || rows[1].Last == rows[0].Last || rows[1].Thread == rows[0].Thread || rows[1].HeadOID != "head" {
		t.Fatalf("episode identities: %v", rows)
	}
	for i, row := range rows {
		if StalePRWake(ctx, st, row.Kind, url, "head", row.At, "open", "head", false, at.Add(6*time.Second)) != (i == 0) {
			t.Fatalf("wrong freshness for row %d", i)
		}
	}
}

func TestConflictCanceledCleanReplay(t *testing.T) {
	const url = "https://github.com/example/repo/pull/17"
	for _, tc := range []struct {
		name   string
		offset int
		want   bool
	}{
		{"delayed", 1, false},
		{"retry", 2, false},
		{"equal to cancellation", 3, false},
		{"fresh", 4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st := t.Context(), conflictReceipts{}
			at := func(i int) time.Time { return time.Unix(int64(i), 0).UTC() }
			publish := func(i int, base string, want bool) {
				t.Helper()
				event := connector.InboxThing{Kind: "review_conflict", Last: "head", HeadOID: "head", Thread: "thread", At: at(i)}
				added, err := PublishSynthetic(ctx, st, url+"\nhead", base, event, func(connector.InboxThing) error { return nil })
				if err != nil || added != want {
					t.Fatalf("conflict at %d added=%t want=%t err=%v", i, added, want, err)
				}
			}
			clean := func(i int) {
				t.Helper()
				if err := ObserveClean(ctx, st, url, "head", "base", at(i)); err != nil {
					t.Fatal(err)
				}
			}
			publish(0, "base", true)
			clean(2)
			publish(3, "base", false)

			// Reload only the serialized settings before another worker reports.
			data, err := json.Marshal(st)
			if err != nil {
				t.Fatal(err)
			}
			st = nil
			if err := json.Unmarshal(data, &st); err != nil {
				t.Fatal(err)
			}
			clean(tc.offset)
			publish(5, "next", tc.want)
		})
	}
}

func TestConflictSameTimeDisagreement(t *testing.T) {
	at := time.Now()
	for _, firstClean := range []bool{true, false} {
		var latest LatestPR
		latest.Observe("open", "h", firstClean, !firstClean, at)
		latest.Observe("open", "h", !firstClean, firstClean, at)
		latest.Observe("closed", "h", false, false, at.Add(-time.Second))
		if latest.Stale(t.Context(), nil, "review_conflict", "url", "h", at) {
			t.Fatalf("blocked equal-time disagreement, first clean=%v", firstClean)
		}
		latest.Observe("open", "b", false, false, at.Add(time.Second))
		if !latest.Stale(t.Context(), nil, "review_conflict", "url", "h", at) {
			t.Fatal("newer unambiguous evidence ignored")
		}
	}
}

// A tried or delivered recipient must not get another input through the
// never-attempted recovery path. A failed save must retain its retry identity.
func TestScopedConflictRecoveryReceipt(t *testing.T) {
	ctx, st, at := t.Context(), conflictReceipts{}, time.Now().UTC()
	const url = "https://github.com/example/repo/pull/17"
	event := connector.InboxThing{Kind: "review_conflict", HeadOID: "h", Last: "h", Thread: "thread", At: at}
	var cursor string
	publish := func(want, fail bool) {
		t.Helper()
		added, err := PublishSynthetic(ctx, st, url+"\nh", "base", event, func(row connector.InboxThing) error {
			if fail {
				cursor = row.Last
				return errors.New("save failed")
			}
			if cursor != "" && cursor != row.Last {
				t.Fatalf("retry changed cursor from %q to %q", cursor, row.Last)
			}
			return nil
		})
		if added != want || (err != nil) != fail {
			t.Fatalf("added=%t err=%v", added, err)
		}
		event.At = event.At.Add(time.Second)
	}
	publish(true, false)
	for _, owner := range []*assistantwire.ExternalInboxDelivery{{Tried: true}, {Delivered: true}, nil} {
		work := assistantwire.ExternalInboxWork{ExternalInboxEvent: assistantwire.ExternalInboxEvent{Cursor: "h"}, Plan: &assistantwire.ExternalInboxPlan{Owner: owner}}
		if err := RememberSuppression(ctx, st, work, event.Kind, url, "h", at); err != nil {
			t.Fatal(err)
		}
		publish(false, owner == nil)
	}
	if cursor == "" || cursor == "h" {
		t.Fatal("no fresh cursor for unsent work")
	}
	publish(true, false)
	publish(false, false)
}

func TestConflictNewHeadWithoutState(t *testing.T) {
	at := time.Now()
	var latest LatestPR
	latest.Observe("", "b", false, true, at.Add(time.Second))
	stale := func(head string) bool {
		return latest.Stale(t.Context(), nil, "review_conflict", "url", head, at)
	}
	if !stale("a") || stale("b") || stale("") {
		t.Fatal("only the previous conflict head should be rejected")
	}
	latest.Observe("", "a", false, true, at.Add(time.Second))
	if stale("a") {
		t.Fatal("equal-time disagreement cannot disprove the conflict")
	}
}

func TestConflictRearmProperty(t *testing.T) {
	ctx := t.Context()
	const url = "https://github.com/example/repo/pull/17"
	rapid.Check(t, func(t *rapid.T) {
		st := conflictReceipts{}
		// One boundary covers both a published conflict and a same-base
		// cancellation. A run of clean reports starts at its first observation.
		boundary, candidate, cleanBase := 0, 0, ""
		report := func(clean bool, tick int, base string) {
			at := time.Unix(int64(tick), 0).UTC()
			if clean {
				if err := ObserveClean(ctx, st, url, "head", base, at); err != nil {
					t.Fatal(err)
				}
				if tick > max(boundary, candidate) && base != cleanBase {
					candidate, cleanBase = tick, base
				}
				return
			}
			rearm := candidate != 0 && tick > candidate
			want := boundary == 0 || rearm && base != cleanBase
			event := connector.InboxThing{Kind: "review_conflict", Last: "head", Thread: "thread", At: at}
			saved := 0
			got, err := PublishSynthetic(ctx, st, url+"\nhead", base, event, func(connector.InboxThing) error { saved++; return nil })
			if err != nil || got != want || saved > 1 || (saved == 1) != want {
				t.Fatalf("conflict %s at %d after boundary %d, clean %s at %d: got=%t saved=%d want=%t err=%v", base, tick, boundary, cleanBase, candidate, got, saved, want, err)
			}
			if want || rearm {
				boundary, candidate, cleanBase = tick, 0, ""
			}
		}
		report(false, 1, "a")
		for range 30 {
			if rapid.IntRange(0, 3).Draw(t, "reload") == 0 {
				data, err := json.Marshal(st)
				if err != nil {
					t.Fatal(err)
				}
				st = nil
				if err := json.Unmarshal(data, &st); err != nil {
					t.Fatal(err)
				}
			}
			report(rapid.Bool().Draw(t, "clean"), rapid.IntRange(1, 12).Draw(t, "time"), rapid.SampledFrom([]string{"a", "b"}).Draw(t, "base"))
		}
		// Always probe liveness after the random prefix.
		report(true, 13, "c")
		report(false, 14, "d")
	})
}
