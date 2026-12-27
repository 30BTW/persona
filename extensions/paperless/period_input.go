package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

const (
	periodTool       = "paperless_periods"
	maxMonths        = 36
	maxPeriodMatches = 300
	periodDetailSize = 15
	periodPageSize   = 25
	monthLayout      = "2006-01"
)

type periodQuery struct {
	From          string `json:"from_month"`
	Through       string `json:"through_month"`
	Correspondent int64  `json:"correspondent_id,omitempty"`
	DocumentType  int64  `json:"document_type_id,omitempty"`
	Tag           int64  `json:"tag_id,omitempty"`
	Months        int    `json:"period_months"`
	Expected      int    `json:"expected_per_period"`
	Detail        string `json:"detail_period,omitempty"`
	Offset        int    `json:"offset,omitempty"`
	Revision      string `json:"revision,omitempty"`
	first, last   time.Time
	groups        int
}

func periodDefinition() tool {
	month := func(description string) map[string]any {
		return map[string]any{"type": "string", "pattern": "^[0-9]{4}-(0[1-9]|1[0-2])$", "description": description}
	}
	id := func(description string) map[string]any {
		return map[string]any{"type": "integer", "minimum": 1, "description": description}
	}
	return tool{Name: periodTool,
		Description: "Count matching Paperless documents by stored document date for recurring filing checks. Supply at least one exact tag, correspondent or document type. State which saved dates and filters the counts use. A gap only means no accessible records matched. Never infer a missed payment, a missing original or a duplicate from counts. Request detail_period only for an explicit request for individual records.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"from_month", "through_month"},
			"properties": map[string]any{
				"from_month":          month("First month, inclusive. This anchors the groups."),
				"through_month":       month("Last month, inclusive. Up to 36 months, with no partial groups."),
				"correspondent_id":    id("Exact correspondent ID from paperless_correspondents."),
				"document_type_id":    id("Exact document type ID from the archive."),
				"tag_id":              id("Exact tag ID from paperless_tags. All supplied filters must match."),
				"period_months":       map[string]any{"type": "integer", "enum": []int{1, 3, 6, 12}, "description": "Consecutive months per group. Default 1."},
				"expected_per_period": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Expected matching documents per group. Default 1."},
				"detail_period":       month("Optional starting month of one group. Returns its document IDs and saved dates."),
				"offset":              map[string]any{"type": "integer", "minimum": 0, "maximum": maxPeriodMatches - 1, "description": "Use a returned next_offset for individual documents."},
				"revision":            map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$", "description": "Revision of this report. Supply it when continuing a detail page."},
			}},
	}
}

func parsePeriods(raw json.RawMessage) (periodQuery, error) {
	invalid := fmt.Errorf("%w: choose a month range, whole groups and at least one exact archive filter", errInvalidInput)
	bad := func() (periodQuery, error) { return periodQuery{}, invalid }
	var fields map[string]json.RawMessage
	if decodeStrictObject(raw, &fields, 4096, false) != nil {
		return bad()
	}
	q := periodQuery{Months: 1, Expected: 1}
	targets := map[string]any{
		"from_month": &q.From, "through_month": &q.Through, "tag_id": &q.Tag, "document_type_id": &q.DocumentType,
		"correspondent_id": &q.Correspondent, "period_months": &q.Months, "expected_per_period": &q.Expected,
		"detail_period": &q.Detail, "revision": &q.Revision, "offset": &q.Offset,
	}
	for key, val := range fields {
		dst, ok := targets[key]
		if !ok || bytes.Equal(bytes.TrimSpace(val), []byte("null")) || json.Unmarshal(val, dst) != nil {
			return bad()
		}
	}
	if (fields["tag_id"] != nil && q.Tag <= 0) || (fields["correspondent_id"] != nil && q.Correspondent <= 0) ||
		(fields["document_type_id"] != nil && q.DocumentType <= 0) || (q.Tag == 0 && q.Correspondent == 0 && q.DocumentType == 0) {
		return bad()
	}
	switch q.Months {
	case 1, 3, 6, 12:
	default:
		return bad()
	}
	if q.Expected < 1 || q.Expected > 20 {
		return bad()
	}
	first, err := time.Parse(monthLayout, q.From)
	last, endErr := time.Parse(monthLayout, q.Through)
	if err != nil || endErr != nil || first.Year() < 1 || last.Before(first) {
		return bad()
	}
	span := monthsBetween(first, last) + 1
	if span > maxMonths || span%q.Months != 0 {
		return bad()
	}
	q.first, q.last, q.groups = first, last.AddDate(0, 1, -1), span/q.Months
	if fields["detail_period"] != nil {
		detail, err := time.Parse(monthLayout, q.Detail)
		if err != nil || detail.Before(first) || detail.After(last) || monthsBetween(first, detail)%q.Months != 0 {
			return bad()
		}
	}
	if fields["offset"] != nil && q.Detail == "" || q.Offset < 0 || q.Offset >= maxPeriodMatches || q.Offset%periodDetailSize != 0 || q.Offset > 0 && q.Revision == "" {
		return bad()
	}
	if fields["revision"] != nil {
		if _, err := hex.DecodeString(q.Revision); err != nil || len(q.Revision) != 64 {
			return bad()
		}
	}
	return q, nil
}

func monthsBetween(from, to time.Time) int {
	return (to.Year()-from.Year())*12 + int(to.Month()-from.Month())
}
