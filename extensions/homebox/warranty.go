package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
)

// The entity list omits warranty fields. Project only the fields involved
// in this review from each selected detail. Missing flags are distinct from
// false, and a missing date field is distinct from a recorded empty date.
type warrantyDetail struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Type     *warrantyType `json:"entityType"`
	Archived *bool         `json:"archived"`
	Sold     *string       `json:"soldDate"`
	Lifetime *bool         `json:"lifetimeWarranty"`
	Expires  *string       `json:"warrantyExpires"`
	Updated  string        `json:"updatedAt"`
}

type warrantyType struct {
	Location *bool `json:"isLocation"`
}

func (item *warrantyDetail) UnmarshalJSON(raw []byte) error {
	type record warrantyDetail
	return decodeStrictJSONObject(raw, (*record)(item), 512<<10, strictJSONOptions{allowUnknown: true, exactStructKeys: true})
}

func (kind *warrantyType) UnmarshalJSON(raw []byte) error {
	type record warrantyType
	return decodeStrictJSONObject(raw, (*record)(kind), 32<<10, strictJSONOptions{allowUnknown: true, exactStructKeys: true})
}

type warrantyRow struct {
	Number     int    `json:"row"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status"`
	Expires    string `json:"recorded_date,omitempty"`
	Days       *int   `json:"days_from_reference,omitempty"`
	Exportable bool   `json:"exportable"`
}

type warrantyReport struct {
	AsOf     string         `json:"as_of"`
	Through  string         `json:"through"`
	Names    bool           `json:"include_names"`
	Counts   map[string]int `json:"counts"`
	Upcoming []int          `json:"upcoming_rows"`
	Rows     []warrantyRow  `json:"rows"`
	Revision string         `json:"revision"`
}

func warrantyLabel(raw, token string) string {
	name := strings.Map(func(r rune) rune {
		if isBidiControl(r) || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	name = strings.Join(strings.Fields(name), " ")
	return clipText(redactSecrets(name, token), 100)
}

func warrantyStatus(item warrantyDetail, ref time.Time, days int) warrantyRow {
	switch {
	case item.Archived != nil && *item.Archived:
		return warrantyRow{Status: "archived"}
	case item.Type != nil && item.Type.Location != nil && *item.Type.Location:
		return warrantyRow{Status: "location"}
	case item.Archived == nil || item.Type == nil || item.Type.Location == nil || item.Sold == nil:
		return warrantyRow{Status: "incomplete"}
	case *item.Sold != "":
		if _, ok := warrantyDate(*item.Sold); !ok {
			return warrantyRow{Status: "invalid_date"}
		}
		return warrantyRow{Status: "sale_recorded"}
	case item.Lifetime == nil || item.Expires == nil:
		return warrantyRow{Status: "incomplete"}
	case *item.Lifetime && *item.Expires != "":
		return warrantyRow{Status: "conflict"}
	case *item.Lifetime:
		return warrantyRow{Status: "lifetime_flag"}
	case *item.Expires == "":
		return warrantyRow{Status: "missing"}
	}
	day, ok := warrantyDate(*item.Expires)
	if !ok {
		return warrantyRow{Status: "invalid_date"}
	}
	// Both dates are civil days represented at UTC midnight. Unix seconds
	// also cover intervals too long for a Go duration.
	delta := int((day.Unix() - ref.Unix()) / 86400)
	row := warrantyRow{Expires: *item.Expires, Days: &delta, Exportable: delta >= 0}
	switch {
	case delta < 0:
		row.Status = "past"
	case delta == 0:
		row.Status = "today"
	case delta <= days:
		row.Status = "upcoming"
	default:
		row.Status = "later"
	}
	return row
}

// One bounded, sequential read per requested UUID. Return no partial
// inventory when the connection changes or a later response fails.
func (a *app) reviewWarranties(ctx context.Context, c *client, q warrantyRequest) (warrantyReport, error) {
	ref, _ := warrantyDate(q.AsOf)
	report := warrantyReport{AsOf: q.AsOf, Through: ref.AddDate(0, 0, q.Days).Format(time.DateOnly), Names: q.Names,
		Counts: map[string]int{}, Upcoming: []int{}}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	// A connection-local nonce lets a restart invalidate approvals without
	// incorporating a bearer secret or an instance address into the report.
	if err := enc.Encode([]string{"warranty-review-v1", c.reviewScope, report.AsOf, report.Through}); err != nil {
		return warrantyReport{}, errWarrantyRecord
	}
	if err := enc.Encode(q.Names); err != nil {
		return warrantyReport{}, errWarrantyRecord
	}
	for i, id := range q.IDs {
		if err := ctx.Err(); err != nil {
			return warrantyReport{}, err
		}
		if current, _, _ := a.snapshot(); current != c {
			return warrantyReport{}, errWarrantyStale
		}
		var item warrantyDetail
		_, err := c.do(ctx, http.MethodGet, "/v1/entities/"+id, nil, nil, &item)
		if current, _, _ := a.snapshot(); current != c {
			return warrantyReport{}, errWarrantyStale
		}
		if err != nil {
			return warrantyReport{}, warrantyReadError(err)
		}
		if !validEntityID(item.ID) || strings.ToLower(item.ID) != id {
			return warrantyReport{}, errWarrantyRecord
		}
		if err := enc.Encode(item); err != nil {
			return warrantyReport{}, errWarrantyRecord
		}
		row := warrantyStatus(item, ref, q.Days)
		row.Number = i + 1
		if q.Names {
			row.Name = warrantyLabel(item.Name, c.token)
		}
		report.Rows = append(report.Rows, row)
		report.Counts[row.Status]++
		if row.Status == "today" || row.Status == "upcoming" {
			report.Upcoming = append(report.Upcoming, row.Number)
		}
	}
	if err := ctx.Err(); err != nil {
		return warrantyReport{}, err
	}
	slices.SortFunc(report.Upcoming, func(a, b int) int {
		return cmp.Or(strings.Compare(report.Rows[a-1].Expires, report.Rows[b-1].Expires), cmp.Compare(a, b))
	})
	report.Revision = hex.EncodeToString(hash.Sum(nil))
	return report, nil
}

func warrantyReadError(err error) error {
	for _, known := range []error{context.Canceled, context.DeadlineExceeded, errToken, errNotConfigured, errNotFound,
		errRateLimited, errUnavailable, errEmptyResponse, errInvalidJSON, errOversized} {
		if errors.Is(err, known) {
			return known
		}
	}
	return errWarrantyRecord
}

func (a *app) warrantyTool(ctx context.Context, c *client, raw json.RawMessage, calendar bool) (string, error) {
	q, err := readWarrantyRequest(raw, calendar)
	if err != nil {
		return "", err
	}
	r, err := a.reviewWarranties(ctx, c, q)
	a.record(c, err)
	if err != nil {
		return "", err
	}
	var result any = r
	if calendar {
		if q.Revision != r.Revision {
			return "", errWarrantyStale
		}
		result, err = warrantyCalendar(r, q, time.Now())
		if err != nil {
			return "", err
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		return "", errWarrantyRecord
	}
	if current, _, _ := a.snapshot(); current != c {
		return "", errWarrantyStale
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return string(data), nil
}
