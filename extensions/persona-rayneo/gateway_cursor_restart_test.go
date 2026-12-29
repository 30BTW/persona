package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func pageWithWindow(startMS, endMS int64, next string, xs ...json.RawMessage) transport.Page {
	if xs == nil {
		xs = []json.RawMessage{}
	}
	p := transport.Page{
		Window: encode(map[string]int64{"start_ms": startMS, "end_ms": endMS}),
		Items:  xs,
	}
	if next != "" {
		p.NextCursor = &next
	}
	return p
}

// TestGatewayCursorRestartResetsPagesVersionsAndWindow reproduces all three
// state leaks when a mid-poll cursor expires and gatewayPull restarts from head:
// 1. Stale versions from abandoned page 1 causing false gateway_conflict on edited clips.
// 2. Stale window.To from abandoned page 1 falsely quarantining fresh items in the restarted window.
// 3. Stale pages from abandoned page 1 leaking removed/pre-restart records into KB commits.
func TestGatewayCursorRestartResetsPagesVersionsAndWindow(t *testing.T) {
	s, h, at := gateSetup(t)
	winStart := at - 10_000
	winEndOld := at + 1_000
	winEndNew := at + 5_000

	oldEdited := syntheticItem("rec-edited", "clip-1", "before-restart-text", at+100)
	abandonedOnly := syntheticItem("rec-abandoned", "clip-gone", "abandoned-only-text", at+200)
	newEdited := syntheticItem("rec-edited", "clip-1", "after-restart-corrected-text", at+100)
	freshInNewWindow := syntheticItem("rec-fresh", "clip-new", "fresh-after-old-window", at+3_000)

	calls := 0
	s.portal.client = func(_ context.Context, _ int, cursor *string) (transport.Page, *ext.Error) {
		calls++
		switch calls {
		case 1:
			if cursor != nil {
				t.Fatalf("call 1 expected nil cursor, got %q", *cursor)
			}
			return pageWithWindow(winStart, winEndOld, "expired-cursor", oldEdited, abandonedOnly), nil
		case 2:
			if cursor == nil || *cursor != "expired-cursor" {
				t.Fatalf("call 2 expected expired-cursor, got %v", cursor)
			}
			return transport.Page{}, gatewayFaultCode("tool_invalid_cursor")
		case 3:
			if cursor != nil {
				t.Fatalf("call 3 expected nil cursor after restart, got %q", *cursor)
			}
			return pageWithWindow(winStart+500, winEndNew, "", newEdited, freshInNewWindow), nil
		default:
			t.Fatalf("unexpected call %d", calls)
			return transport.Page{}, nil
		}
	}

	st := gateRun(t, s)
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	if st.Quarantined != 0 {
		t.Fatalf("st.Quarantined = %d, want 0 (stale pre-restart window leaked)", st.Quarantined)
	}
	if st.Records != 2 || len(h.docs) != 2 {
		t.Fatalf("records = %d, docs = %d, want 2 (abandoned page leaked)", st.Records, len(h.docs))
	}

	abandonedDocID := wire.KBDocID("rayneo-gateway-" + hashID("rayneo/lifelog/v1/rec-abandoned"))
	if _, exists := h.docs[abandonedDocID]; exists {
		t.Fatal("abandoned pre-restart record was committed to KB")
	}

	editedDocID := wire.KBDocID("rayneo-gateway-" + hashID("rayneo/lifelog/v1/rec-edited"))
	editedDoc, ok := h.docs[editedDocID]
	if !ok {
		t.Fatal("missing rec-edited document")
	}
	if !strings.Contains(editedDoc.Body, "after-restart-corrected-text") || strings.Contains(editedDoc.Body, "before-restart-text") {
		t.Fatalf("rec-edited body has stale content: %q", editedDoc.Body)
	}

	freshDocID := wire.KBDocID("rayneo-gateway-" + hashID("rayneo/lifelog/v1/rec-fresh"))
	freshDoc, ok := h.docs[freshDocID]
	if !ok || !strings.Contains(freshDoc.Body, "fresh-after-old-window") {
		t.Fatalf("rec-fresh missing or quarantined: ok=%v", ok)
	}
}

// TestGatewayCursorRestartEquivalentToFreshPullProperty checks that regardless
// of pre-restart pages, window shifts, or clip mutations before cursor expiry,
// a restarted pull commits the exact same KB documents and counts as a clean
// pull against only the post-restart pages.
func TestGatewayCursorRestartEquivalentToFreshPullProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		baseAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second).UnixMilli()
		prePages := rapid.IntRange(1, 3).Draw(rt, "prePages")
		postPages := rapid.IntRange(1, 3).Draw(rt, "postPages")
		windowShift := rapid.Int64Range(0, 60_000).Draw(rt, "windowShift")

		preStart := baseAt - 20_000
		preEnd := baseAt + 10_000
		postStart := preStart + windowShift
		postEnd := preEnd + windowShift

		// Build pre-restart pages with overlapping and unique records.
		abandoned := make([]transport.Page, prePages)
		for i := 0; i < prePages; i++ {
			next := fmt.Sprintf("pre-%d", i+1)
			recName := fmt.Sprintf("rec-shared-%d", i)
			onlyName := fmt.Sprintf("rec-pre-only-%d", i)
			abandoned[i] = pageWithWindow(
				preStart, preEnd, next,
				syntheticItem(recName, "c1", fmt.Sprintf("pre-v1-%d", i), baseAt+int64(i*10)),
				syntheticItem(onlyName, "c1", fmt.Sprintf("pre-only-%d", i), baseAt+int64(i*10)+1),
			)
		}

		// Build post-restart pages with mutated shared clips and new timestamps in the shifted window.
		fresh := make([]transport.Page, postPages)
		for i := 0; i < postPages; i++ {
			next := ""
			if i+1 < postPages {
				next = fmt.Sprintf("post-%d", i+1)
			}
			recName := fmt.Sprintf("rec-shared-%d", i)
			newName := fmt.Sprintf("rec-post-new-%d", i)
			ts := max(baseAt+int64(i*10), postStart+100)
			freshTS := min(postEnd-10, max(baseAt+5_000, postEnd-500+int64(i*10)))
			if freshTS < postStart {
				freshTS = postStart + int64(i*10)
			}
			fresh[i] = pageWithWindow(
				postStart, postEnd, next,
				syntheticItem(recName, "c1", fmt.Sprintf("post-v2-%d", i), ts),
				syntheticItem(newName, "c2", fmt.Sprintf("post-fresh-%d", i), freshTS),
			)
		}

		// Run 1: abandoned pages -> cursor expiry -> fresh pages.
		sRestart, hRestart, _ := gateSetup(t)
		sRestart.portal.since = baseAt
		step := 0
		sRestart.portal.client = func(_ context.Context, _ int, cursor *string) (transport.Page, *ext.Error) {
			defer func() { step++ }()
			if step < len(abandoned) {
				return abandoned[step], nil
			}
			if step == len(abandoned) {
				return transport.Page{}, gatewayFaultCode("tool_invalid_cursor")
			}
			idx := step - len(abandoned) - 1
			return fresh[idx], nil
		}
		stRestart := gateRun(t, sRestart)

		// Run 2: clean pull with only fresh pages.
		sClean, hClean, _ := gateSetup(t)
		sClean.portal.since = baseAt
		cleanStep := 0
		sClean.portal.client = func(_ context.Context, _ int, _ *string) (transport.Page, *ext.Error) {
			p := fresh[cleanStep]
			cleanStep++
			return p, nil
		}
		stClean := gateRun(t, sClean)

		if stRestart.Records != stClean.Records || stRestart.Clips != stClean.Clips || stRestart.Quarantined != stClean.Quarantined {
			rt.Fatalf("restart status %+v != clean status %+v", stRestart, stClean)
		}
		if len(hRestart.docs) != len(hClean.docs) {
			rt.Fatalf("restart doc count %d != clean doc count %d", len(hRestart.docs), len(hClean.docs))
		}
		for id, wantDoc := range hClean.docs {
			gotDoc, ok := hRestart.docs[id]
			if !ok {
				rt.Fatalf("restart missing doc %s", id)
			}
			if gotDoc.Body != wantDoc.Body {
				rt.Fatalf("doc %s body mismatch after restart", id)
			}
		}
	})
}
