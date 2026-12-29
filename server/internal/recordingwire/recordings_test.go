package recordingwire

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// Compile-time locks for the recording IDs and closed lifecycle fields tightened in this slice.
var (
	recordingFieldTypeCheck       Recording
	recordingStateFieldTypeCheck  RecordingState
	recordingPutFieldTypeCheck    RecordingPut
	recordingUploadFieldTypeCheck RecordingUpload
	meetingRefFieldTypeCheck      MeetingRef

	_ *ID                 = &recordingFieldTypeCheck.ID
	_ *RecordingKind      = &recordingFieldTypeCheck.Kind
	_ *MinutesState       = &recordingFieldTypeCheck.MinutesState
	_ *MinutesState       = &recordingFieldTypeCheck.RecapState
	_ *ID                 = &recordingStateFieldTypeCheck.ID
	_ *RecordingKind      = &recordingStateFieldTypeCheck.Kind
	_ *MinutesState       = &recordingStateFieldTypeCheck.MinutesState
	_ *MinutesState       = &recordingStateFieldTypeCheck.RecapState
	_ *RecordingPutStatus = &recordingPutFieldTypeCheck.Status
	_ *RecordingKind      = &recordingUploadFieldTypeCheck.Kind
	_ *MeetingRefKind     = &meetingRefFieldTypeCheck.Kind
	_ *ItemID             = &meetingRefFieldTypeCheck.ID
)

func TestDayCoverageKeepsWatchDiagnosticsAcrossStorage(t *testing.T) {
	for _, raw := range []string{
		`{"to":3}`,
		`{"watch":{"state":"stopped","build":42,"pending":0,"transfer_error":"none","stop_source":"unknown"},"to":3}`,
	} {
		var coverage RecordingCoverage
		if err := json.Unmarshal([]byte(raw), &coverage); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(coverage)
		if err != nil || string(encoded) != raw {
			t.Fatalf("round trip: %s %v", encoded, err)
		}
		var old struct {
			To float64 `json:"to"`
		}
		if err := json.Unmarshal(encoded, &old); err != nil || old.To != 3 {
			t.Fatalf("old reader: %+v %v", old, err)
		}
	}
}

func TestRecordingTypedFieldsJSONRoundTrip(t *testing.T) {
	at := time.Date(2026, 11, 10, 14, 30, 0, 0, time.UTC)
	rec := Recording{
		ID:           ID("a0000000-0000-4000-8000-000000000001"),
		Name:         "Design sync",
		StartedAt:    at,
		Duration:     12.5,
		Device:       "phone",
		Complete:     true,
		Updated:      at.Add(time.Minute),
		Kind:         RecordingMeeting,
		Meeting:      &MeetingRef{Kind: MeetingRefEvents, ID: ItemID("event-1"), Name: "Design sync"},
		MinutesState: MinutesReady,
		RecapState:   MinutesPending,
	}
	const want = `{"id":"a0000000-0000-4000-8000-000000000001","name":"Design sync","revision":0,"started_at":"2026-11-10T14:30:00Z","duration":12.5,"device":"phone","complete":true,"segments":0,"chars":0,"updated":"2026-11-10T14:31:00Z","kind":"meeting","meeting":{"kind":"events","id":"event-1","name":"Design sync"},"minutes_state":"ready","recap_state":"pending","relevance":0,"tagged_at":"0001-01-01T00:00:00Z"}`

	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal Recording: %v", err)
	}
	if string(raw) != want {
		t.Fatalf("Recording JSON:\n got: %s\nwant: %s", raw, want)
	}
	var back Recording
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal Recording: %v", err)
	}
	if !reflect.DeepEqual(back, rec) {
		t.Fatalf("Recording round trip:\n got: %+v\nwant: %+v", back, rec)
	}

	state := RecordingState{
		ID:           ID("a0000000-0000-4000-8000-000000000002"),
		Revision:     7,
		Complete:     true,
		StartedAt:    at,
		MinutesState: MinutesPending,
		Kind:         RecordingDay,
		RecapState:   MinutesReady,
	}
	const wantState = `{"id":"a0000000-0000-4000-8000-000000000002","revision":7,"complete":true,"started_at":"2026-11-10T14:30:00Z","minutes_state":"pending","kind":"day","recap_state":"ready"}`
	rawState, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal RecordingState: %v", err)
	}
	if string(rawState) != wantState {
		t.Fatalf("RecordingState JSON:\n got: %s\nwant: %s", rawState, wantState)
	}
	var stateBack RecordingState
	if err := json.Unmarshal(rawState, &stateBack); err != nil {
		t.Fatalf("unmarshal RecordingState: %v", err)
	}
	if !reflect.DeepEqual(stateBack, state) {
		t.Fatalf("RecordingState round trip:\n got: %+v\nwant: %+v", stateBack, state)
	}

	upload := RecordingUpload{Kind: RecordingMeeting}
	const wantUpload = `{"revision":0,"started_at":"0001-01-01T00:00:00Z","duration":0,"language":"","device":"","title":"","bookmarks":null,"segments":null,"complete":false,"kind":"meeting"}`
	rawUpload, err := json.Marshal(upload)
	if err != nil {
		t.Fatalf("marshal RecordingUpload: %v", err)
	}
	if string(rawUpload) != wantUpload {
		t.Fatalf("RecordingUpload JSON:\n got: %s\nwant: %s", rawUpload, wantUpload)
	}
	var uploadBack RecordingUpload
	if err := json.Unmarshal(rawUpload, &uploadBack); err != nil {
		t.Fatalf("unmarshal RecordingUpload: %v", err)
	}
	if uploadBack.Kind != upload.Kind {
		t.Fatalf("RecordingUpload kind round trip = %q, want %q", uploadBack.Kind, upload.Kind)
	}
}

func TestRecordingTypedFieldsKeepUnknownJSONStrings(t *testing.T) {
	raw := []byte(`{"id":"future-record","kind":"future-kind","meeting":{"kind":"future-calendar","id":"future-item","name":"Future"},"minutes_state":"future-minutes","recap_state":"future-recap"}`)
	var rec Recording
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("unmarshal future Recording: %v", err)
	}
	if rec.ID != ID("future-record") || rec.Kind != RecordingKind("future-kind") ||
		rec.MinutesState != MinutesState("future-minutes") || rec.RecapState != MinutesState("future-recap") {
		t.Fatalf("future Recording fields changed: %+v", rec)
	}
	if rec.Meeting == nil || rec.Meeting.Kind != MeetingRefKind("future-calendar") || rec.Meeting.ID != ItemID("future-item") {
		t.Fatalf("future MeetingRef changed: %+v", rec.Meeting)
	}
	if rec.Kind.Valid() || rec.MinutesState.Valid() || rec.RecapState.Valid() || rec.Meeting.Kind.Valid() {
		t.Fatalf("unknown values must not become valid known values: %+v", rec)
	}

	encoded, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal future Recording: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatalf("read future Recording JSON: %v", err)
	}
	for key, want := range map[string]string{
		"id": "future-record", "kind": "future-kind", "minutes_state": "future-minutes", "recap_state": "future-recap",
	} {
		if got := wire[key]; got != want {
			t.Errorf("future Recording %s = %#v, want %q", key, got, want)
		}
	}
	meeting, ok := wire["meeting"].(map[string]any)
	if !ok || meeting["kind"] != "future-calendar" || meeting["id"] != "future-item" {
		t.Errorf("future MeetingRef JSON = %#v", wire["meeting"])
	}

	var upload RecordingUpload
	if err := json.Unmarshal([]byte(`{"kind":"future-upload-kind"}`), &upload); err != nil {
		t.Fatalf("unmarshal future RecordingUpload: %v", err)
	}
	if upload.Kind != RecordingKind("future-upload-kind") {
		t.Fatalf("future upload kind = %q", upload.Kind)
	}
	encodedUpload, err := json.Marshal(upload)
	if err != nil {
		t.Fatalf("marshal future RecordingUpload: %v", err)
	}
	var uploadWire map[string]any
	if err := json.Unmarshal(encodedUpload, &uploadWire); err != nil {
		t.Fatalf("read future RecordingUpload JSON: %v", err)
	}
	if uploadWire["kind"] != "future-upload-kind" {
		t.Errorf("future RecordingUpload kind JSON = %#v", uploadWire["kind"])
	}

	var state RecordingState
	stateRaw := []byte(`{"id":"future-state","kind":"future-state-kind","minutes_state":"future-state-minutes","recap_state":"future-state-recap"}`)
	if err := json.Unmarshal(stateRaw, &state); err != nil {
		t.Fatalf("unmarshal future RecordingState: %v", err)
	}
	if state.ID != ID("future-state") || state.Kind != RecordingKind("future-state-kind") ||
		state.MinutesState != MinutesState("future-state-minutes") || state.RecapState != MinutesState("future-state-recap") {
		t.Fatalf("future RecordingState fields changed: %+v", state)
	}
	encodedState, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal future RecordingState: %v", err)
	}
	var stateWire map[string]any
	if err := json.Unmarshal(encodedState, &stateWire); err != nil {
		t.Fatalf("read future RecordingState JSON: %v", err)
	}
	for key, want := range map[string]string{
		"id": "future-state", "kind": "future-state-kind", "minutes_state": "future-state-minutes", "recap_state": "future-state-recap",
	} {
		if got := stateWire[key]; got != want {
			t.Errorf("future RecordingState %s = %#v, want %q", key, got, want)
		}
	}
}

func TestRecordingTypedValuesAndConversions(t *testing.T) {
	for _, kind := range []MeetingRefKind{MeetingRefEvents, MeetingRefMeetings, MeetingRefRecordings} {
		if !kind.Valid() {
			t.Errorf("known meeting reference kind %q is not valid", kind)
		}
	}
	entry := DayRecapEntry{Meeting: &MeetingRef{Kind: MeetingRefRecordings}}
	if !entry.Meeting.Kind.Valid() {
		t.Error("a recording referenced by a day recap must be a valid MeetingRefKind")
	}
	for _, kind := range []RecordingKind{RecordingNote, RecordingMeeting, RecordingDay} {
		if !kind.Valid() {
			t.Errorf("known recording kind %q is not valid", kind)
		}
	}
	for _, state := range []MinutesState{MinutesPending, MinutesReady, MinutesFailed} {
		if !state.Valid() {
			t.Errorf("known minutes state %q is not valid", state)
		}
	}
	for _, status := range []RecordingPutStatus{RecordingStored, RecordingStale, RecordingExpired} {
		if !status.Valid() {
			t.Errorf("known put status %q is not valid", status)
		}
	}
	if (RecordingKind("")).Valid() || (MinutesState("")).Valid() || (RecordingPutStatus("")).Valid() ||
		(MeetingRefKind("")).Valid() {
		t.Error("empty values are not non-empty known enum values")
	}
	if got := string(ID("record-1")); got != "record-1" {
		t.Errorf("ID conversion = %q", got)
	}
	if got := string(ItemID("item-1")); got != "item-1" {
		t.Errorf("ItemID conversion = %q", got)
	}
	if got := string(RecordingPutStatus("stale")); got != "stale" {
		t.Errorf("RecordingPutStatus conversion = %q", got)
	}
}
