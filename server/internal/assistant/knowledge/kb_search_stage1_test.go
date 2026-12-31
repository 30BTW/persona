package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestKBSearchRPCStopErrorFailsClosed(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		cause  string
		want   error
	}{
		{name: "complete", reason: kbwire.SearchStopComplete, cause: kbwire.SearchCauseNone},
		{name: "result cap", reason: kbwire.SearchStopResultLimit, cause: kbwire.SearchCauseResultLimit},
		{name: "queue timeout", reason: kbwire.SearchStopQueueTimeout, cause: kbwire.SearchCauseDeadline, want: errKBSearchQueue},
		{name: "scan deadline", reason: kbwire.SearchStopScanTruncated, cause: kbwire.SearchCauseDeadline, want: errKBSearchBudget},
		{name: "scan unknown", reason: kbwire.SearchStopScanTruncated, cause: kbwire.SearchCauseUnknown, want: errKBSearchIncomplete},
		{name: "partial deadline", reason: kbwire.SearchStopPartialResults, cause: kbwire.SearchCauseDeadline, want: errKBSearchBudget},
		{name: "canceled", reason: kbwire.SearchStopCanceled, cause: kbwire.SearchCauseCanceled, want: context.Canceled},
		{name: "incomplete", reason: kbwire.SearchStopIncomplete, cause: kbwire.SearchCauseUnknown, want: errKBSearchIncomplete},
		{name: "unknown future stop fails closed", reason: "future-stop-value", cause: "future-cause", want: errKBSearchIncomplete},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := kbSearchRPCStopError(tc.reason, tc.cause)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("stop %s returned unexpected error %v", tc.reason, got)
				}
				return
			}
			if !errors.Is(got, tc.want) {
				t.Fatalf("stop %s/%s error = %v, want %v", tc.reason, tc.cause, got, tc.want)
			}
		})
	}
}

func TestMeetingNoFilteredZeroAfterCapIs503(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	const id = "55555555-5555-4555-8555-555555555555"
	meeting, err := json.Marshal(recordingwire.Meeting{
		Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingNo: "123456789"},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.Store.Dir, kb.KindRecording, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meeting.json"), meeting, 0o600); err != nil {
		t.Fatal(err)
	}
	res := []kb.Result{{Entry: kb.Entry{ID: id, Kind: kb.KindRecording}}}
	filtered, matched := filterKBMeetingNo(e, kb.KindRecording, "999888777", res)
	if matched || len(filtered) != 0 {
		t.Fatalf("conflicting meeting number was not filtered: matched=%v results=%d", matched, len(filtered))
	}
	// The post-filter check must treat a capped/interrupted search whose display results became zero as an
	// interrupted zero rather than a confident "no match" response.
	if !kbSearchFailed(len(filtered), kbwire.SearchStopResultLimit) {
		t.Fatal("a zero displayable result after a result cap was treated as a completed empty search")
	}
	rec := httptest.NewRecorder()
	writeKBSearchIncomplete(rec, kbwire.SearchStopResultLimit, kbwire.SearchCauseResultLimit)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "kb_search_incomplete") ||
		!strings.Contains(body, kbwire.SearchStopResultLimit) || !strings.Contains(body, `"retryable":true`) {
		t.Fatalf("incomplete response lost its closed metadata: %s", body)
	}
}
