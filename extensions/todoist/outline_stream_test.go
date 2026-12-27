package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Stream the same small description repeatedly. The complete response is
// above the old extra cutoff, without building a second page-sized fixture.
func TestOutlineWithMultibyteDescriptionsUsesTheTransportLimit(t *testing.T) {
	description := strings.Repeat("界", 7500)
	if len(description)*apiPageSize <= 1<<20 || len(description)*apiPageSize >= maxResponseBody {
		t.Fatal("fixture no longer covers the two limits")
	}
	a, calls := outlineApp(t, func(call int, cursor string, w http.ResponseWriter) {
		fmt.Fprint(w, `{"results":[`)
		for i := range apiPageSize {
			if i != 0 {
				fmt.Fprint(w, ",")
			}
			fmt.Fprintf(w, `{"id":"task-%d","project_id":"p","priority":1,"content":"Action %d","description":"%s","duration":{"unit":"minute","amount":5}}`, i, i, description)
		}
		fmt.Fprint(w, `],"next_cursor":null}`)
	})
	r := readOutline(t, a, map[string]any{"project_id": "p", "limit": 2})
	if r.Matches != apiPageSize || len(r.Rows) != 2 || r.Total.Work.Minutes != 5*apiPageSize ||
		r.Total.Work.Leaves != apiPageSize || calls.Load() != 1 {
		t.Fatal("incomplete projection", r.Total, calls.Load())
	}
	out, _ := json.Marshal(r)
	if strings.Contains(string(out), "界") || strings.Contains(string(out), "description") {
		t.Fatal("retained ignored descriptions")
	}
}

const compactOutline = `{"next_cursor":null,"results":[{"id":"child","priority":2,"content":"Question","project_id":"p","parent_id":"root","due":{"date":"2028-01-05","string":"private due wording","is_recurring":false},"description":"private-description"},{"id":"root","content":"Read","project_id":"p","priority":1}],"metadata":{"page":1,"extra":[true,false,{"k":"v"}]}}`

type pieceReader struct {
	text   string
	chunk  int
	read   int
	finish error
}

func (r *pieceReader) Read(p []byte) (int, error) {
	if r.read == len(r.text) {
		if r.finish != nil {
			return 0, r.finish
		}
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), r.chunk)], r.text[r.read:])
	r.read += n
	return n, nil
}

func TestOutlineStreamHandlesSplitRunesAndExactByteBudget(t *testing.T) {
	data := strings.Replace(compactOutline, "Question", "Café 🍋", 1)
	for _, chunk := range []int{1, 2, 3, 7, 64, 1024} {
		var p outlinePage
		body := &pieceReader{text: data, chunk: chunk}
		if err := p.readBounded(t.Context(), body, int64(len(data))); err != nil || len(p.items) != 2 || p.items[0].Content != "Café 🍋" ||
			p.items[0].Due == nil || p.items[0].Due.String != "" || body.read != len(data) {
			t.Fatal(chunk, p, err)
		}
		if err := p.readBounded(t.Context(), strings.NewReader(data+" "), int64(len(data))); !errors.Is(err, errOutlineBodyLimit) ||
			p.items != nil || p.next != "" {
			t.Fatal("extra byte was accepted or old result retained", chunk, err)
		}
	}
}

func TestOutlineStreamFailsClosedOnLateDataErrors(t *testing.T) {
	for _, bad := range []string{
		compactOutline + " {}", compactOutline + " x", strings.TrimSuffix(compactOutline, "}"),
		strings.Replace(compactOutline, `"root","content"`, `"root","id":"again","content"`, 1),
		strings.Replace(compactOutline, `"private-description"`, `{"x":1,"X":2}`, 1),
		strings.Replace(compactOutline, `"private-description"`, "\"\xff\"", 1),
		strings.Replace(compactOutline, `"extra":`, `"EXTRA":true,"extra":`, 1),
		strings.Replace(compactOutline, `"metadata":`, `"metadata":null,"metadata":`, 1),
		strings.Replace(compactOutline, `"next_cursor":null`, `"next_cursor":"first","next_cursor":null`, 1),
		strings.Replace(compactOutline, `"next_cursor":null`, `"next_cursor":"bad\nvalue"`, 1),
		strings.Replace(compactOutline, `"next_cursor":null`, `"next_cursor":1`, 1),
		strings.Replace(compactOutline, `"next_cursor"`, `"Next_cursor"`, 1),
		strings.Replace(compactOutline, `"results":`, `"results":[],"results":`, 1),
		strings.Replace(compactOutline, `"results":`, `"results":[null]}`, 1),
		`{"results":null,"next_cursor":null}`, `{"results":[],"next_cursor":"x"}`,
		`{"results":[]}`, `{"next_cursor":null}`, `{"results":{},"next_cursor":null}`,
	} {
		p := outlinePage{next: "old", items: []outlineTask{{ID: "old"}}}
		if err := p.readResponse(t.Context(), &pieceReader{text: bad, chunk: 11}); err == nil || p.items != nil || p.next != "" ||
			strings.Contains(err.Error(), "private-") {
			t.Fatalf("unreliable stream result: %+v %v", p, err)
		}
	}
	body := &pieceReader{text: compactOutline, chunk: 17, finish: errors.New("private-response")}
	var p outlinePage
	if err := p.readResponse(t.Context(), body); !errors.Is(err, errUnavailable) || p.items != nil || strings.Contains(err.Error(), "private-response") {
		t.Fatal("lost late transport error", p, err)
	}
}

func TestOutlinePageRejectsAnExtraTaskBeforeReadingItsContents(t *testing.T) {
	const item = `{"id":"task","project_id":"p","content":"Title","priority":1}`
	prefix := `{"results":[` + strings.Repeat(item+",", apiPageSize)
	data := prefix + `{"description":"` + strings.Repeat("x", 16<<10) + `"}],"next_cursor":null}`
	body := &pieceReader{text: data, chunk: 13}
	var page outlinePage
	if err := page.readResponse(t.Context(), body); !errors.Is(err, errOutlineData) || page.items != nil || body.read > len(prefix)+32 {
		t.Fatalf("read %d bytes after reaching row limit, error %v", body.read-len(prefix), err)
	}
}

func TestOutlineStreamKeepsTheOriginalDepthLimit(t *testing.T) {
	for _, extra := range []int{0, 1} {
		depth := maxJSONNestDepth - 3 + extra // envelope, results and task already open
		nested := strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth)
		data := `{"results":[{"detail":` + nested + `}],"next_cursor":null}`
		var page outlinePage
		err := page.readResponse(t.Context(), strings.NewReader(data))
		if (err != nil) != (extra == 1) {
			t.Errorf("extra levels %d: %v", extra, err)
		}
	}
}

func TestOutlineStreamStopsAtCancellationAndHandlesEmptyProjects(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	body := &pieceReader{text: compactOutline, chunk: 2}
	var p outlinePage
	if err := p.readResponse(ctx, body); !errors.Is(err, context.Canceled) || body.read != 0 || p.items != nil {
		t.Fatal(body.read, err)
	}
	if err := p.readResponse(t.Context(), strings.NewReader(`{"results":[],"next_cursor":null}`)); err != nil || p.items == nil || len(p.items) != 0 {
		t.Fatal("empty result treated as an incomplete page", p, err)
	}
	if err := p.readResponse(t.Context(), strings.NewReader(compactOutline)); err != nil {
		t.Fatal(err)
	}
	first := p.items[0]
	if err := p.readResponse(t.Context(), strings.NewReader(strings.Replace(compactOutline, "private-description", "unrelated", 1))); err != nil ||
		!reflect.DeepEqual(first, p.items[0]) {
		t.Fatal("unused source text changed the projection", err)
	}
}

func TestOutlineSecondPassDetectsRemovedAddedAndChangedTasks(t *testing.T) {
	for _, kind := range []string{"removed", "added", "changed", "reordered"} {
		t.Run(kind, func(t *testing.T) {
			a, _ := outlineApp(t, func(n int, cursor string, w http.ResponseWriter) {
				rows := outlineFixture()
				if n > 2 {
					switch kind {
					case "removed":
						rows = rows[:len(rows)-1]
					case "added":
						rows = append(rows, outlineTask{ID: "extra", Project: "p", Priority: 2, Content: "Extra"})
					case "changed":
						rows[2].Duration.Amount++
					case "reordered":
						rows[0], rows[5] = rows[5], rows[0]
					}
				}
				if cursor == "" {
					writeOutlinePage(w, rows[:3], "tail")
					return
				}
				writeOutlinePage(w, rows[3:], nil)
			})
			text, err := a.callTool(t.Context(), nil, "todoist_outline", json.RawMessage(`{"project_id":"p"}`))
			if kind == "reordered" {
				if err != nil || text == "" {
					t.Fatal("same set rejected", err)
				}
			} else if !errors.Is(err, errOutlineStale) || text != "" {
				t.Fatal("changed project accepted", err)
			}
		})
	}
}

func TestOutlineOrdinaryTaskListStillSupportsDescriptions(t *testing.T) {
	a, calls := outlineApp(t, func(_ int, _ string, w http.ResponseWriter) { fmt.Fprint(w, compactOutline) })
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	items, more, err := a.api().tasks(ctx, "p", 1)
	if err != nil || more || calls.Load() != 1 || len(items) != 2 || items[0].Description != "private-description" {
		t.Fatal("ordinary task data went through the outline projection", more, err)
	}
}

type cancellingOutlineReader struct {
	body   *pieceReader
	cancel context.CancelFunc
}

func (r cancellingOutlineReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if r.body.read >= 512 {
		r.cancel()
	}
	return n, err
}

func TestOutlineCancellationDuringDescriptionAbandonsThePage(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input := &pieceReader{text: strings.Replace(compactOutline, "private-description", strings.Repeat("x", 2048), 1), chunk: 7}
	var page outlinePage
	if err := page.readResponse(ctx, cancellingOutlineReader{body: input, cancel: cancel}); !errors.Is(err, context.Canceled) ||
		page.items != nil || input.read > 526 {
		t.Fatal("kept reading after cancellation", err, input.read)
	}
}

func TestOutlineMetadataAndCursorStillUseTheOriginalStrictness(t *testing.T) {
	for _, fragment := range []string{
		`"bad": {"k":1,"K":2}`,
		`"bad": [{"key":true,"key":false}]`,
		`"bad": [` + strings.Repeat("[", maxJSONNestDepth) + "0" + strings.Repeat("]", maxJSONNestDepth) + "]",
		`"bad":"` + "\xff" + `"`,
		`"Next_Cursor":null`,
	} {
		body := `{"results":[],"next_cursor":null,` + fragment + "}"
		var page outlinePage
		if err := page.readResponse(t.Context(), strings.NewReader(body)); err == nil || page.items != nil {
			t.Fatal("accepted malformed metadata")
		}
	}
}
