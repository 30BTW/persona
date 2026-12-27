package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func focusDoc(id string, words int64, progress string) queueDocument {
	return queueDocument{ID: id, Title: "Read " + id, Category: "article", Location: "later", Words: &words,
		Progress: json.RawMessage(progress), Saved: "2027-03-01T14:00:00Z"}
}

func focusRequest(minutes int) sessionRequest {
	return sessionRequest{Location: "later", Minutes: minutes, Pace: 100, Switch: 1, Limit: 5, Pages: 1, Partial: true}
}

func focusResult(t *testing.T, q sessionRequest, docs ...queueDocument) sessionReport {
	t.Helper()
	r, err := planReading(t.Context(), q, queueSnapshot{docs: docs, total: len(docs), pages: 1})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func focusIDs(p readingPlan) []string {
	var ids []string
	for _, item := range p.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func TestSessionComparesFinishingAndResumingWithoutDoubleSpending(t *testing.T) {
	q := focusRequest(10)
	docs := []queueDocument{focusDoc("new-b", 400, "0"), focusDoc("long", 4000, "0.75"), focusDoc("started", 1000, "0.5"), focusDoc("new-a", 400, "0")}
	r := focusResult(t, q, docs...)
	if !slices.Equal(focusIDs(r.Finish), []string{"started", "new-a"}) ||
		r.Finish.Finishes != 2 || r.Finish.Continued != 1 || r.Finish.ReadMinutes != 9 ||
		r.Finish.ChangeMinutes != 1 || r.Finish.Unused != 0 || r.Finish.Words != 900 {
		t.Fatalf("finish plan: %+v", r.Finish)
	}
	if !slices.Equal(focusIDs(r.Resume), []string{"long"}) || r.Resume.ReadMinutes != 10 ||
		r.Resume.Finishes != 1 || r.Resume.Continued != 1 || r.Resume.ChangeMinutes != 0 || r.Resume.Words != 1000 {
		t.Fatalf("resume plan: %+v", r.Resume)
	}
	slices.Reverse(docs)
	if again := focusResult(t, q, docs...); !reflect.DeepEqual(again, r) {
		t.Fatal("order depends on response ordering")
	}
}

func TestSessionPartialReadingAndTightSwitch(t *testing.T) {
	q := focusRequest(5)
	r := focusResult(t, q, focusDoc("one", 600, "0.1"), focusDoc("two", 1000, "0"))
	for _, plan := range []readingPlan{r.Finish, r.Resume} {
		if len(plan.Items) != 1 || plan.Items[0].Finish || plan.Items[0].Words != 500 || plan.Items[0].Left != 40 ||
			plan.Items[0].Remaining != 540 || plan.Finishes != 0 || plan.Unused != 0 {
			t.Fatal(plan)
		}
	}
	q.Partial = false
	r = focusResult(t, q, focusDoc("one", 600, "0.1"))
	if len(r.Finish.Items) > 0 || len(r.Resume.Items) > 0 || r.Finish.Unused != 5 || r.Resume.Unused != 5 {
		t.Fatal(r)
	}
	q.Partial = true
	r = focusResult(t, q, focusDoc("one", 400, "0"), focusDoc("two", 900, "0"))
	if r.Finish.Unused != 1 || r.Finish.ChangeMinutes != 0 || len(r.Finish.Items) != 1 {
		t.Fatal("charged switch with no following reading", r.Finish)
	}
	q.Minutes = 6
	r = focusResult(t, q, focusDoc("one", 400, "0"), focusDoc("two", 900, "0"))
	if r.Finish.Finishes != 1 || len(r.Finish.Items) != 2 || r.Finish.ChangeMinutes != 1 ||
		r.Finish.Items[1].Words != 100 || r.Finish.Items[1].Left != 800 {
		t.Fatal(r.Finish)
	}
}

func TestSessionProgressIsARecordedFractionAndMissingIsUnknown(t *testing.T) {
	q := focusRequest(12)
	noCount := focusDoc("missing", 0, "0.5")
	noCount.Words = nil
	child := focusDoc("highlight", 100, "0")
	child.Parent = "parent"
	media := focusDoc("video", 1200, "0")
	media.Category = "video"
	note := focusDoc("note", 123, "0")
	note.Category = "note"
	r := focusResult(t, q, focusDoc("valid", 1000, "0.7"), focusDoc("fraction", 3, "0.66"),
		focusDoc("finished", 100, "1"), noCount, child, media, note,
		focusDoc("nil", 10, "null"), focusDoc("unknown", 0, "0"), focusDoc("out", 120, "1.1"))
	if r.Queue.Loaded != 10 || r.Queue.Eligible != 2 || r.Queue.Complete != 1 || r.Queue.UnknownLength != 2 ||
		r.Queue.UnknownProgress != 2 || r.Queue.Unsupported != 3 || r.Queue.Remaining != 302 {
		t.Fatal(r.Queue)
	}
	if r.Finish.Finishes != 2 || r.Finish.ReadMinutes != 4 || r.Finish.Words != 302 {
		t.Fatal(r.Finish)
	}
	for _, item := range r.Finish.Items {
		if item.ID == "valid" && item.Remaining != 300 || item.ID == "fraction" && item.Remaining != 2 {
			t.Fatal("rounded before calculating remaining words", item)
		}
	}
	for _, bad := range []string{"null", "true", `"0.5"`, "-1", "1.01", "1e99999999", "1e-999999", "not a fraction"} {
		if _, ok := readingFraction(json.RawMessage(bad)); ok {
			t.Fatal("accepted bad fraction", bad)
		}
	}
}

func TestSessionTieBreaksByProgressAgeAndStableID(t *testing.T) {
	q := focusRequest(4)
	q.Limit = 1
	older := focusDoc("z", 600, "0.5")
	older.Saved = "2026-02-28T15:00:00+03:00"
	newer := focusDoc("a", 600, "0.5")
	r := focusResult(t, q, newer, older, focusDoc("new", 400, "0"))
	for _, plan := range []readingPlan{r.Finish, r.Resume} {
		if len(plan.Items) != 1 || plan.Items[0].ID != "z" || plan.Continued != 1 || plan.Unused != 1 {
			t.Fatal(plan)
		}
	}
	older.Saved = "invalid"
	if got := focusResult(t, q, newer, older); got.Finish.Items[0].ID != "a" || got.Resume.Items[0].ID != "a" {
		t.Fatal(got)
	}
}

func TestSessionFinishPlanAgainstAllSubsets(t *testing.T) {
	// Small independent oracle. No project fixtures or remote reads.
	docs := []queueDocument{
		focusDoc("A", 400, "0.25"), focusDoc("B", 190, "0"), focusDoc("C", 60, "0"),
		focusDoc("D", 1000, "0.5"), focusDoc("E", 502, "0"), focusDoc("F", 600, "0.5"),
	}
	remaining := []int{300, 190, 60, 500, 502, 300}
	started := []bool{true, false, false, true, false, true}
	for budget := 1; budget <= 16; budget++ {
		for _, overhead := range []int{0, 1, 3} {
			q := focusRequest(budget)
			q.Switch, q.Limit, q.Partial = overhead, 4, false
			r := focusResult(t, q, docs...)
			bestN, bestStarted, bestWords := 0, 0, 0
			for mask := 1; mask < 1<<len(docs); mask++ {
				count, continued, words, cost := 0, 0, 0, 0
				for i, w := range remaining {
					if mask&(1<<i) == 0 {
						continue
					}
					if count > 0 {
						cost += overhead
					}
					cost += (w + 99) / 100
					count++
					words += w
					if started[i] {
						continued++
					}
				}
				if cost > budget || count > q.Limit {
					continue
				}
				if count > bestN || count == bestN && (continued > bestStarted || continued == bestStarted && words > bestWords) {
					bestN, bestStarted, bestWords = count, continued, words
				}
			}
			if r.Finish.Finishes != bestN || r.Finish.Continued != bestStarted || r.Finish.Words != int64(bestWords) {
				t.Fatalf("budget %d switch %d: got %+v, want %d %d %d", budget, overhead, r.Finish, bestN, bestStarted, bestWords)
			}
			for _, p := range []readingPlan{r.Finish, r.Resume} {
				if p.ReadMinutes+p.ChangeMinutes+p.Unused != budget || p.Unused < 0 || len(p.Items) > q.Limit {
					t.Fatal(p)
				}
				seen := map[string]bool{}
				for _, item := range p.Items {
					if seen[item.ID] || item.Minutes <= 0 || item.Remaining != item.Words+item.Left || !item.Finish {
						t.Fatal(item)
					}
					seen[item.ID] = true
				}
			}
		}
	}
}

func TestSessionRejectsTooMuchInputAndSupportsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := planReading(ctx, focusRequest(30), queueSnapshot{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	docs := make([]queueDocument, maxSessionDocs+1)
	for i := range docs {
		docs[i] = focusDoc(fmt.Sprint(i), 1, "0")
	}
	if _, err := planReading(t.Context(), focusRequest(30), queueSnapshot{docs: docs, total: len(docs), pages: 4}); err == nil {
		t.Fatal("unbounded queue input")
	}
}
