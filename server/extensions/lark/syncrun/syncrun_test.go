package syncrun

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

// A search that found nothing or failed is said in the log.
func TestSearchOutcomeIsLogged(t *testing.T) {
	var logs []string
	r := &run{env: Env{Logf: func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) }}}
	none := `{"v":2,"done":true,"last_hits":0,"windows_checked":1,"zero_runs":2}`
	r.logSearchOutcome(map[string]string{syncread.ResDocSearch: none, syncread.ResMinuteSearch: none}, []syncread.ResourceError{
		{Resource: syncread.ResDocSearch, Kind: syncread.ErrKindTransient, Detail: "503"},
	})
	text := strings.Join(logs, "\n")
	if !strings.Contains(text, "docs_search failed (transient): 503") ||
		!strings.Contains(text, "docs_search completed with 0 hits (windows=1, zero_runs=2)") ||
		!strings.Contains(text, "minutes_search completed with 0 hits (windows=1, zero_runs=2)") {
		t.Fatalf("unexpected search outcome logs:\n%s", text)
	}
}

// The log says which minutes were kept without their transcript, and how many other documents were kept
// without their content.
func TestLogUnreadableNamesMinutesAndCountsDocuments(t *testing.T) {
	var logs []string
	r := &run{env: Env{Logf: func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) }}}
	r.logUnreadable(syncread.Result{Docs: []syncread.Doc{
		{ObjType: "minutes", ObjToken: "obcnM20000000000", Note: "unreadable: get minute (permission denied, code 2091005)"},
		{ObjType: "docx", ObjToken: "doxN", Note: "unreadable: docx blocks (forbidden, code 1770032)"},
		{ObjType: "docx", ObjToken: "dox000000000039xxxxxxxxxxxx", Body: "fine"},
	}})
	if len(logs) != 2 || !strings.Contains(logs[0], "minute obcnM20000000000") || !strings.Contains(logs[0], "permission denied") || !strings.Contains(logs[1], "1 documents") {
		t.Fatalf("logs = %q", logs)
	}
}

// Rows propagates canonical Item.Signals for documents and leaves Signals empty for meetings (minutes).
func TestOutboxRowsPropagateDocSignals(t *testing.T) {
	b := syncread.Binding{Key: "primary~a1", AccountID: "feishu:tenant_x:ou_owner"}
	res := syncread.Result{
		Docs: []syncread.Doc{
			{
				Key:      syncread.KeyDoc + "dox000000000001xxxxxxxxxxxx",
				Kind:     "docs",
				ObjToken: "dox000000000001xxxxxxxxxxxx",
				ObjType:  "docx",
				Title:    "Authored And Viewed",
				Revision: 2,
				Body:     "hello",
				At:       syncreadtest.Now,
				Signals:  []string{syncread.SignalViewed, syncread.SignalAuthored, syncread.SignalViewed},
			},
			{
				Key:      syncread.KeyMinute + "obcn100000000000",
				Kind:     "meetings",
				ObjToken: "obcn100000000000",
				ObjType:  "minutes",
				Title:    "Weekly Sync",
				Revision: 1,
				Body:     "transcript",
				At:       syncreadtest.Now,
				Signals:  []string{syncread.SignalViewed}, // must not leak onto meetings
			},
		},
	}
	rows, _, docs := Rows(b, res, syncreadtest.Now)
	if docs != 2 || len(rows) != 2 {
		t.Fatalf("Rows = %d rows (%d docs), want 2", len(rows), docs)
	}
	var docItem, meetingItem Item
	if err := json.Unmarshal(rows[0].Payload, &docItem); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rows[1].Payload, &meetingItem); err != nil {
		t.Fatal(err)
	}
	if want := []string{syncread.SignalAuthored, syncread.SignalViewed}; !slices.Equal(docItem.Signals, want) {
		t.Errorf("docItem.Signals = %v, want %v", docItem.Signals, want)
	}
	if len(meetingItem.Signals) != 0 {
		t.Errorf("meetingItem.Signals = %v, want empty", meetingItem.Signals)
	}
}
