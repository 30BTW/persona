package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func warrantyFile(t *testing.T, a *app, q map[string]any) warrantyExport {
	t.Helper()
	raw, err := warrantyCall(t, a, warrantyCalendarTool, q)
	if err != nil {
		t.Fatal(err)
	}
	var file warrantyExport
	if err := json.Unmarshal([]byte(raw), &file); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(file.Calendar, "BEGIN:VCALENDAR\r\n") || !strings.HasSuffix(file.Calendar, "END:VCALENDAR\r\n") ||
		strings.Count(file.Calendar, "BEGIN:VEVENT\r\n") != file.Events || strings.Count(file.Calendar, "END:VEVENT\r\n") != file.Events {
		t.Fatalf("incomplete calendar: %q", file.Calendar)
	}
	for _, line := range strings.Split(file.Calendar, "\r\n") {
		if len(line) > 75 || !utf8.ValidString(line) || strings.ContainsAny(line, "\r\n") {
			t.Fatalf("bad fold %q", line)
		}
	}
	file.Calendar = strings.ReplaceAll(file.Calendar, "\r\n ", "")
	for _, v := range []string{testToken, "private notes", "private serial", "private prose", "private shop", warrantyID(1),
		"\r\nATTENDEE", "\r\nORGANIZER", "BEGIN:VALARM", "\r\nMETHOD:", "\r\nURL:"} {
		if strings.Contains(file.Calendar, v) {
			t.Fatalf("unexpected output %q", v)
		}
	}
	return file
}

func TestWarrantyCalendarRespectsSelectionAndLeadAcrossLeapDay(t *testing.T) {
	s := newWarrantyServer(t)
	s.put(1, warrantyItemFixture(1, "2028-03-02"))
	s.put(2, warrantyItemFixture(2, "2028-02-29"))
	s.put(3, warrantyItemFixture(3, "2028-03-01"))
	a := s.app()
	q := warrantyQuery(3)
	r := warrantyReview(t, a, q)
	q["revision"], q["rows"], q["lead_days"] = r.Revision, []int{1, 3}, 1
	out := warrantyFile(t, a, q)
	first, second := "DTSTART;VALUE=DATE:20280229", "DTSTART;VALUE=DATE:20280301"
	if out.Events != 2 || out.Lead != 1 || out.Names || strings.Contains(out.Calendar, "private") ||
		!strings.Contains(out.Calendar, first) || !strings.Contains(out.Calendar, second) ||
		strings.Index(out.Calendar, first) > strings.Index(out.Calendar, second) ||
		strings.Contains(out.Calendar, "Item 2") || !strings.Contains(out.Calendar, "Item 3") ||
		strings.Count(out.Calendar, "TRANSP:TRANSPARENT") != 2 || strings.Count(out.Calendar, "CLASS:PRIVATE") != 2 {
		t.Fatal(out.Calendar)
	}
	q["rows"], q["lead_days"] = []int{1, 2}, 2
	if text, err := warrantyCall(t, a, warrantyCalendarTool, q); text != "" || !errors.Is(err, errWarrantyLead) {
		t.Fatal("partial calendar after early reminder", err)
	}
	q["lead_days"] = 0
	q["rows"] = []int{3, 3}
	if _, err := warrantyCall(t, a, warrantyCalendarTool, q); !errors.Is(err, errWarrantySelection) {
		t.Error(err)
	}
}

func TestWarrantyNamesRequireANewReviewAndCannotInsertProperties(t *testing.T) {
	s := newWarrantyServer(t)
	item := warrantyItemFixture(1, "2028-02-29")
	item["name"] = "Desk, chair; cable\\plug\r\nATTENDEE:private\u202e " + testToken + strings.Repeat("本", 90)
	s.put(1, item)
	a := s.app()
	q := warrantyQuery(1)
	unnamed := warrantyReview(t, a, q)
	q["include_names"], q["revision"], q["rows"] = true, unnamed.Revision, []int{1}
	if _, err := warrantyCall(t, a, warrantyCalendarTool, q); !errors.Is(err, errWarrantyStale) {
		t.Fatal("name disclosure was not reviewed", err)
	}
	delete(q, "revision")
	delete(q, "rows")
	reviewed := warrantyReview(t, a, q)
	if len(reviewed.Rows) != 1 || strings.ContainsAny(reviewed.Rows[0].Name, "\r\n\u202e") || strings.Contains(reviewed.Rows[0].Name, testToken) {
		t.Fatalf("label was not normalized: %+v", reviewed)
	}
	q["revision"], q["rows"] = reviewed.Revision, []int{1}
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		q["language"] = language
		file := warrantyFile(t, a, q)
		if !file.Names || !strings.Contains(file.Calendar, warrantyLabels[language].review) ||
			!strings.Contains(file.Calendar, `Desk\, chair\; cable\\plug`) || !strings.Contains(file.Calendar, "本") ||
			strings.Contains(file.Calendar, "\u202e") {
			t.Fatal(language, file.Calendar)
		}
	}
}

func TestWarrantyChangedRowsOrScopeInvalidateTheReviewedBatch(t *testing.T) {
	for _, change := range []string{"order", "date", "revision", "days", "clock", "credentials", "other", "label"} {
		t.Run(change, func(t *testing.T) {
			s := newWarrantyServer(t)
			for i := 1; i <= 2; i++ {
				s.put(i, warrantyItemFixture(i, "2028-03-01"))
			}
			a := s.app()
			q := warrantyQuery(2)
			r := warrantyReview(t, a, q)
			q["revision"], q["rows"] = r.Revision, []int{1}
			switch change {
			case "order":
				q["entity_ids"] = []string{warrantyID(2), warrantyID(1)}
			case "date":
				s.put(1, warrantyItemFixture(1, "2028-03-02"))
			case "revision":
				q["revision"] = strings.Repeat("a", 64)
			case "days":
				q["days"] = 8
			case "clock":
				q["as_of"] = "2028-02-29"
			case "credentials":
				a.install(newClient(s.url, testToken), nil, nil)
			case "other":
				s.put(2, warrantyItemFixture(2, "2028-03-03"))
			case "label":
				item := warrantyItemFixture(1, "2028-03-01")
				item["name"] = "updated"
				s.put(1, item)
			}
			if text, err := warrantyCall(t, a, warrantyCalendarTool, q); text != "" || !errors.Is(err, errWarrantyStale) {
				t.Fatal("served stale calendar", change, text, err)
			}
		})
	}
}

func TestWarrantyReplacingConnectionDuringReadReturnsNoOldData(t *testing.T) {
	a := newApp()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.install(newClient("", ""), nil, nil)
		_ = json.NewEncoder(w).Encode(warrantyItemFixture(1, "2028-02-29"))
	}))
	t.Cleanup(srv.Close)
	a.install(newClient(srv.URL, testToken), nil, nil)
	if text, err := warrantyCall(t, a, warrantyDatesTool, warrantyQuery(1)); text != "" || !errors.Is(err, errWarrantyStale) {
		t.Fatal(text, err)
	}
	status := a.status()
	if status["state"] != "not_configured" || status["error"] != nil || status["last_sync"] != nil {
		t.Fatal(status)
	}
}

func TestWarrantyDatesAndUIDsDoNotDependOnHostClockOrRowOrder(t *testing.T) {
	s := newWarrantyServer(t)
	s.put(1, warrantyItemFixture(1, "2028-03-01"))
	s.put(2, warrantyItemFixture(2, "2028-02-29"))
	a := s.app()
	var uid string
	for i := range 2 {
		q := warrantyQuery(2)
		if i == 1 {
			q["entity_ids"] = []string{warrantyID(2), warrantyID(1)}
		}
		r := warrantyReview(t, a, q)
		q["revision"], q["rows"] = r.Revision, []int{i + 1}
		raw, _ := json.Marshal(q)
		in, err := readWarrantyRequest(raw, true)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2028, 2, 28, 3, 4, 5, 0, time.FixedZone("east", 8*3600))
		file, err := warrantyCalendar(r, in, at)
		if err != nil || !strings.Contains(file.Calendar, "DTSTAMP:20280227T190405Z") || !strings.Contains(file.Calendar, "DTSTART;VALUE=DATE:20280301") {
			t.Fatal(err, file.Calendar)
		}
		var got string
		for _, line := range strings.Split(file.Calendar, "\r\n") {
			if strings.HasPrefix(line, "UID:") {
				got = line
			}
		}
		if got == "" || i == 1 && got != uid {
			t.Fatalf("identity changed across reviews, row %d", i+1)
		}
		uid = got
	}
}
