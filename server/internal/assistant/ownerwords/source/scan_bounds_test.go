package source

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnerFleetByteBudget(t *testing.T) {
	from, until := ownerT0, ownerT0.Add(time.Hour)
	page := ownerPage{Items: []proto.Item{ownerText(8, from.Add(time.Minute), "A complete first page of words.")}, HasMore: true}
	pageBytes := ownerSize(page, ownerInspectBytes)
	targets := []ownerTarget{
		{machine: "one", machineName: "One", session: "a", title: "A"},
		{machine: "two", machineName: "Two", session: "b", title: "B"},
		{machine: "three", machineName: "Three", session: "c", title: "C"},
	}
	for _, readers := range []int{1, ownerReaders} {
		t.Run(string(rune('0'+readers)), func(t *testing.T) {
			var calls atomic.Int64
			read := func(context.Context, string, string, int) (ownerPage, error) { calls.Add(1); return page, nil }
			sc := ownerScanBounded(context.Background(), targets, from, until, read, nil, 20, readers, pageBytes, ownerRetainBytes)
			if !sc.limited || len(sc.lines) != 1 || len(sc.incomplete) != 1 || len(sc.unread) != 2 {
				t.Fatalf("lines=%d incomplete=%v unread=%v limited=%v", len(sc.lines), sc.incomplete, sc.unread, sc.limited)
			}
			if calls.Load() > int64(readers) {
				t.Fatalf("continued after the budget: %d calls", calls.Load())
			}
			for _, gaps := range [][]ownerGap{sc.unread, sc.incomplete} {
				for _, gap := range gaps {
					if !strings.Contains(gap.text, "fleet byte budget") {
						t.Fatalf("gap lost the byte bound: %v", gap)
					}
				}
			}
		})
	}
	// Retention has its own smaller cap, even while inspected pages still fit.
	sc := ownerScanBounded(context.Background(), targets, from, until, func(context.Context, string, string, int) (ownerPage, error) {
		return page, nil
	}, nil, 20, ownerReaders, ownerInspectBytes, 1)
	if !sc.limited || len(sc.lines) != 0 || len(sc.incomplete) != 1 || len(sc.unread) != 2 {
		t.Fatalf("retention limit: %+v", sc)
	}
}

func TestOwnerParallelScanMatchesSerial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from, until := ownerT0, ownerT0.Add(time.Hour)
		words := "Please check the exact message that this other session has sent."
		at := from.Add(5 * time.Minute)
		targets := []ownerTarget{
			{machine: "receiver", machineName: "Receiver", session: "r"},
			{machine: "first", machineName: "First", session: "a"},
			{machine: "last", machineName: "Last", session: "b"},
		}
		pages := map[string]ownerPage{
			"receiver": {Items: []proto.Item{ownerText(1, at, words), ownerText(2, at.Add(time.Second), "A second distinct message for the next cursor."), ownerText(3, at.Add(2*time.Second), "A third distinct message for the last page.")}},
			"first":    {Items: []proto.Item{ownerToolUse(1, at.Add(-time.Minute), "send", map[string]any{"text": words})}},
			"last":     {Items: []proto.Item{ownerToolUse(1, at.Add(-time.Minute), "send", map[string]any{"text": words})}},
		}
		read := func(_ context.Context, m, _ string, _ int) (ownerPage, error) {
			if m == "first" {
				time.Sleep(3 * time.Millisecond) // sleep-ok: advances only the synctest clock, never wall time
			}
			return pages[m], nil
		}
		for _, budget := range []int{ownerInspectBytes, ownerSize(pages["receiver"], ownerInspectBytes)} {
			serial := ownerScanBounded(context.Background(), targets, from, until, read, nil, 10, 1, budget, ownerRetainBytes)
			parallel := ownerScanBounded(context.Background(), targets, from, until, read, nil, 10, ownerReaders, budget, ownerRetainBytes)
			if !reflect.DeepEqual(serial, parallel) {
				t.Fatalf("parallel scan differs from serial: %+v / %+v", serial, parallel)
			}
			a, b := ownerRowsOf(serial, nil, nil, time.UTC), ownerRowsOf(parallel, nil, nil, time.UTC)
			aj, _ := json.Marshal(a)
			bj, _ := json.Marshal(b)
			if string(aj) != string(bj) {
				t.Fatalf("row JSON differs: %s / %s", aj, bj)
			}
			_, ac := ownerPageOf(a, 0, 1, ownerPageBytes)
			_, bc := ownerPageOf(b, 0, 1, ownerPageBytes)
			if ac != bc {
				t.Fatalf("cursors differ: %q / %q", ac, bc)
			}
		}
	})
}

func TestOwnerScanCompactsRowsAndProofs(t *testing.T) {
	from, until := ownerT0, ownerT0.Add(time.Hour)
	words := "These are enough words to establish a sender from another computer."
	at := from.Add(5 * time.Minute)
	line := ownerText(1, at, words)
	line.ToolInput = json.RawMessage(`{"unused":"payload"}`)
	line.ToolName = "not used by a user row"
	pages := map[string]ownerPage{
		"receiver": {Items: []proto.Item{line, ownerText(2, at, "/skip-command"), {ID: "image", Seq: 3, TS: at, Role: "user", Kind: proto.KindImage}}},
		"sender": {Items: []proto.Item{
			ownerToolUse(1, at.Add(-2*time.Minute), "old", map[string]any{"text": words}),
			ownerToolUse(2, at.Add(-time.Minute), "latest", map[string]any{"text": words}),
			ownerToolUse(3, at.Add(-time.Minute), "unrelated", map[string]any{"text": "not evidence for any line"}),
		}},
	}
	read := func(_ context.Context, m, _ string, _ int) (ownerPage, error) { return pages[m], nil }
	sc := ownerScanTargets(context.Background(), []ownerTarget{{machine: "receiver", session: "r"}, {machine: "sender", session: "s"}}, from, until, read, nil, 10)
	if len(sc.lines) != 1 || len(sc.evidence.calls) != 0 || len(sc.evidence.proofs) != 1 {
		t.Fatalf("not compact: %+v", sc)
	}
	if len(sc.lines[0].line.item.ToolInput) != 0 || sc.lines[0].line.item.ToolName != "" {
		t.Fatal("retained unused item fields")
	}
	for _, c := range sc.evidence.proofs {
		if c.name != "latest" || c.words != "" {
			t.Fatalf("wrong proof: %+v", c)
		}
	}
	rows := ownerRowsOf(sc, nil, nil, time.UTC)
	if len(rows) != 1 || rows[0].Source != ownerSourceAgent || !strings.Contains(rows[0].Why, "latest") {
		t.Fatalf("source changed: %+v", rows)
	}
}

func TestOwnerByteAccountingIncludesOmittedFields(t *testing.T) {
	it := ownerText(1, ownerT0, "small")
	small := ownerSize(it, ownerInspectBytes)
	it.RawTextSHA256 = strings.Repeat("x", 4096)
	if got := ownerSize(it, ownerInspectBytes); got < small+4096 {
		t.Fatalf("JSON-omitted storage escaped accounting: %d", got)
	}
}

func TestOwnerPageRejectsOversizedResponseBeforeDecoding(t *testing.T) {
	var page ownerPage
	err := json.Unmarshal([]byte(`{"items":[],"ignored":"`+strings.Repeat("x", ownerReadPageBytes)+`"}`), &page)
	if err != errOwnerPageBytes || page.Items != nil {
		t.Fatalf("oversized response decoded: %v", err)
	}
}
