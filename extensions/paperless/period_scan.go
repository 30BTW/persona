package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type sparseRecord struct {
	ID            int64   `json:"id"`
	Created       string  `json:"created"`
	Modified      string  `json:"modified"`
	TagIDs        []int64 `json:"tags"`
	Correspondent *int64  `json:"correspondent"`
	DocumentType  *int64  `json:"document_type"`
}

type periodBatch struct {
	Count *int            `json:"count"`
	Next  json.RawMessage `json:"next"`
	Rows  json.RawMessage `json:"results"`
}

func (q periodQuery) params(page int) url.Values {
	values := url.Values{
		"page":               {strconv.Itoa(page)},
		"page_size":          {strconv.Itoa(periodPageSize)},
		"ordering":           {"id"},
		"created__date__gte": {q.first.Format(time.DateOnly)},
		"created__date__lte": {q.last.Format(time.DateOnly)},
	}
	fields := []string{"id", "created", "modified"}
	for _, pair := range []struct {
		field string
		id    int64
	}{
		{"correspondent", q.Correspondent}, {"document_type", q.DocumentType}, {"tags", q.Tag},
	} {
		if pair.id != 0 {
			values.Set(pair.field+"__id", strconv.FormatInt(pair.id, 10))
			fields = append(fields, pair.field)
		}
	}
	values.Set("fields", strings.Join(fields, ","))
	return values
}

// Even when a server ignores a filter, an unrelated record must never
// fill a period. Only identifiers, document dates and change stamps leave
// this boundary. The date is independent of today's server time zone.
func (q periodQuery) validate(row sparseRecord) (periodRecord, error) {
	if row.ID <= 0 || len(row.Created) > 64 || len(row.Modified) > 64 ||
		q.Tag != 0 && !slices.Contains(row.TagIDs, q.Tag) ||
		q.DocumentType != 0 && (row.DocumentType == nil || *row.DocumentType != q.DocumentType) ||
		q.Correspondent != 0 && (row.Correspondent == nil || *row.Correspondent != q.Correspondent) {
		return periodRecord{}, errPeriodData
	}
	date, err := archiveDate(row.Created)
	if err != nil || date.Before(q.first) || date.After(q.last) {
		return periodRecord{}, errPeriodData
	}
	modified, err := time.Parse(time.RFC3339Nano, row.Modified)
	if err != nil || modified.IsZero() {
		return periodRecord{}, errPeriodData
	}
	return periodRecord{ID: row.ID, Date: date, Modified: modified.UTC()}, nil
}

func (b periodBatch) continueAfter(page int) (bool, error) {
	if len(b.Next) == 0 {
		return false, errPeriodData
	}
	var next *string
	if json.Unmarshal(b.Next, &next) != nil {
		return false, errPeriodData
	}
	more, n, err := parseNextPage(next, page)
	// The returned URL is never followed. Only its page number is used
	// for consistency checks. Rebuild all requests against the same client.
	if err != nil || more && n != page+1 {
		return false, errPeriodData
	}
	return more, nil
}

func (q periodQuery) appendRows(ctx context.Context, data json.RawMessage, rows []periodRecord) ([]periodRecord, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if start, err := decoder.Token(); err != nil || start != json.Delim('[') {
		return nil, errPeriodData
	}
	initial := len(rows)
	for decoder.More() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(rows)-initial >= periodPageSize || len(rows) >= maxPeriodMatches {
			return nil, errPeriodData
		}
		var row sparseRecord
		if decoder.Decode(&row) != nil {
			return nil, errPeriodData
		}
		item, err := q.validate(row)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 && rows[len(rows)-1].ID >= item.ID {
			return nil, errPeriodData
		}
		rows = append(rows, item)
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
		return nil, errPeriodData
	}
	return rows, nil
}

type periodReader struct {
	app        *app
	client     *client
	generation uint64
}

func (r periodReader) current(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c, g := r.app.snapshot()
	if g != r.generation || c != r.client {
		return errPeriodChanged
	}
	return nil
}

func (r periodReader) scan(ctx context.Context, q periodQuery) ([]periodRecord, error) {
	rows := []periodRecord{}
	total := -1
	// A server may return fewer records than requested, but the walk
	// must stay bounded even if it advertises a continuation forever.
	for page := 1; page <= maxPeriodMatches/periodPageSize; page++ {
		if err := r.current(ctx); err != nil {
			return nil, err
		}
		var batch periodBatch
		err := r.client.get(ctx, "/api/documents/", q.params(page), &batch)
		if changed := r.current(ctx); changed != nil {
			return nil, changed
		}
		if err != nil {
			return nil, err
		}
		if batch.Count == nil || *batch.Count < 0 {
			return nil, errPeriodData
		}
		if *batch.Count > maxPeriodMatches {
			return nil, errPeriodLimit
		}
		if page == 1 {
			total = *batch.Count
		} else if total != *batch.Count {
			return nil, errPeriodChanged
		}
		previous := len(rows)
		rows, err = q.appendRows(ctx, batch.Rows, rows)
		if err != nil {
			return nil, err
		}
		more, err := batch.continueAfter(page)
		if err != nil || len(rows) > total || more && len(rows) == previous || more != (len(rows) < total) {
			return nil, errPeriodData
		}
		if !more {
			return rows, nil
		}
	}
	return nil, errPeriodLimit
}

func (r periodReader) consistent(ctx context.Context, q periodQuery) ([]periodRecord, error) {
	first, err := r.scan(ctx, q)
	if err != nil {
		return nil, err
	}
	second, err := r.scan(ctx, q)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(first, second) {
		return nil, errPeriodChanged
	}
	return first, nil
}

func (a *app) periodCoverage(ctx context.Context, c *client, generation uint64, raw json.RawMessage) (string, error) {
	q, err := parsePeriods(raw)
	if err != nil {
		return "", err
	}
	reader := periodReader{a, c, generation}
	rows, err := reader.consistent(ctx, q)
	if err != nil {
		switch {
		case errors.Is(err, errPeriodLimit), errors.Is(err, errPeriodChanged), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return "", err
		case errors.Is(err, errToken), errors.Is(err, errRateLimited), errors.Is(err, errNotConfigured), errors.Is(err, errEndpointNotFound), errors.Is(err, errPageNotFound):
		case errors.Is(err, errUnavailable):
			err = errUnavailable
		default:
			err = errPeriodData
		}
		a.record(ctx, generation, err)
		return "", err
	}
	a.record(ctx, generation, nil)
	report, err := reportPeriods(q, rows)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(report)
	if err != nil || len(data) > 32<<10 {
		return "", errPeriodData
	}
	if err := reader.current(ctx); err != nil {
		return "", err
	}
	return string(data), nil
}
