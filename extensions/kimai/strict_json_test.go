package main

import (
	"testing"
)

func TestToolArgsRejectFoldedAndDuplicateKeys(t *testing.T) {
	f := newFakeKimai(t)
	a := f.app()

	t.Run("folded key accepted by encoding/json", func(t *testing.T) {
		_, err := a.callTool(t.Context(), "kimai_timesheets", []byte(`{"View":"recent"}`))
		if err == nil {
			t.Fatal("accepted case-folded top-level key View")
		}
	})
	t.Run("duplicate key", func(t *testing.T) {
		_, err := a.callTool(t.Context(), "kimai_timesheets", []byte(`{"view":"recent","view":"active"}`))
		if err == nil {
			t.Fatal("accepted duplicate top-level key")
		}
	})
	t.Run("unknown key", func(t *testing.T) {
		_, err := a.callTool(t.Context(), "kimai_projects", []byte(`{"project_id":7}`))
		if err == nil {
			t.Fatal("projects accepted an undeclared argument")
		}
	})
}

func TestEnvelopeRejectsFoldedKnownKey(t *testing.T) {
	f := newFakeKimai(t)
	a := f.app()
	raw := []byte(`{"name":"kimai_stop_timesheet","args":{"timesheet_id":42},"REQUEST_ID":"env-1"}`)
	_, err := a.connector(t.Context(), "actions.do", raw)
	if err == nil {
		t.Fatal("connector envelope accepted case-folded request_id spelling")
	}
}
