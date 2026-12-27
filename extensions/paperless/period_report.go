package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

var (
	errPeriodData    = errors.New("Paperless could not verify every matching document date and filter")
	errPeriodChanged = errors.New("the archive or connection changed, request a new period report")
	errPeriodLimit   = errors.New("choose a shorter range or more filters to stay within 300 matching documents")
)

type periodCount struct {
	From    string `json:"from"`
	Through string `json:"through"`
	Matches int    `json:"matches"`
	Missing int    `json:"below_target_by"`
	Extra   int    `json:"above_target_by"`
}

type periodGap struct {
	From    string `json:"from"`
	Through string `json:"through"`
	Periods int    `json:"periods"`
}

type documentRef struct {
	ID   int64  `json:"document_id"`
	Date string `json:"created"`
}

type periodReport struct {
	From      string        `json:"from_month"`
	Through   string        `json:"through_month"`
	Width     int           `json:"period_months"`
	Expected  int           `json:"expected_per_period"`
	Total     int           `json:"matches"`
	Met       int           `json:"at_or_above_target"`
	Above     int           `json:"above_target"`
	Short     int           `json:"below_target"`
	Empty     int           `json:"empty_periods"`
	Missing   int           `json:"total_below_target_by"`
	Longest   *periodGap    `json:"longest_empty_run,omitempty"`
	Periods   []periodCount `json:"periods"`
	Revision  string        `json:"revision"`
	Detail    string        `json:"detail_period,omitempty"`
	Documents []documentRef `json:"documents,omitempty"`
	Next      int           `json:"next_offset,omitempty"`
}

// Preserve the date recorded by Paperless even when an older instance
// returns an offset timestamp that belongs to a different UTC day.
func archiveDate(s string) (time.Time, error) {
	date, err := time.Parse(time.DateOnly, s)
	if err == nil {
		return date, nil
	}
	stamp, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, errPeriodData
	}
	return time.Date(stamp.Year(), stamp.Month(), stamp.Day(), 0, 0, 0, 0, time.UTC), nil
}

type periodRecord struct {
	ID       int64
	Date     time.Time
	Modified time.Time
}

// The caller supplies the same filters to every page. The revision covers
// all matching records, including those outside the requested detail page.
func periodVersion(q periodQuery, rows []periodRecord) (string, error) {
	q.Revision = ""
	q.Offset = 0
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	if enc.Encode("paperless-periods-v1") != nil || enc.Encode(q) != nil || enc.Encode(rows) != nil {
		return "", errPeriodData
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func reportPeriods(q periodQuery, rows []periodRecord) (periodReport, error) {
	version, err := periodVersion(q, rows)
	if err != nil {
		return periodReport{}, err
	}
	if q.Revision != "" && q.Revision != version {
		return periodReport{}, errPeriodChanged
	}
	report := periodReport{From: q.From, Through: q.Through, Width: q.Months, Expected: q.Expected, Revision: version,
		Total: len(rows), Detail: q.Detail, Periods: make([]periodCount, q.groups)}
	for i := range report.Periods {
		first := q.first.AddDate(0, i*q.Months, 0)
		report.Periods[i] = periodCount{From: first.Format(monthLayout), Through: first.AddDate(0, q.Months-1, 0).Format(monthLayout)}
	}
	for _, row := range rows {
		if row.Date.Before(q.first) || row.Date.After(q.last) {
			return periodReport{}, errPeriodData
		}
		group := &report.Periods[monthsBetween(q.first, row.Date)/q.Months]
		group.Matches++
		if group.From == q.Detail {
			report.Documents = append(report.Documents, documentRef{ID: row.ID, Date: row.Date.Format(time.DateOnly)})
		}
	}
	longest := 0
	run := 0
	for i := range report.Periods {
		p := &report.Periods[i]
		p.Missing = max(0, q.Expected-p.Matches)
		p.Extra = max(0, p.Matches-q.Expected)
		report.Missing += p.Missing
		if p.Matches >= q.Expected {
			report.Met++
		} else {
			report.Short++
		}
		if p.Extra > 0 {
			report.Above++
		}
		if p.Matches == 0 {
			report.Empty++
			run++
			if run > longest {
				longest = run
				report.Longest = &periodGap{From: report.Periods[i-run+1].From, Through: p.Through, Periods: run}
			}
		} else {
			run = 0
		}
	}
	if q.Detail != "" {
		slices.SortFunc(report.Documents, func(a, b documentRef) int {
			return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(a.ID, b.ID))
		})
		if q.Offset > 0 && q.Offset >= len(report.Documents) {
			return periodReport{}, errPeriodChanged
		}
		end := min(q.Offset+periodDetailSize, len(report.Documents))
		if end < len(report.Documents) {
			report.Next = end
		}
		report.Documents = report.Documents[q.Offset:end]
	}
	return report, nil
}
