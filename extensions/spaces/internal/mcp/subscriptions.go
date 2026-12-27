package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/subscriptions"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func subscriptionInput() map[string]any {
	return object(map[string]any{
		"space": str("Exact subscription space ID from schema. Can be omitted for a single space."),
		"months": map[string]any{"type": "integer", "minimum": 1, "maximum": subscriptions.MaxMonths,
			"description": "Projection months including the rest of this month. Default 6."},
		"history_months": map[string]any{"type": "integer", "minimum": 1, "maximum": subscriptions.MaxHistoryMonths,
			"description": "Recorded payment months including this month through today. Default 3."},
		"exclude": map[string]any{"type": "array", "minItems": 1, "maxItems": subscriptions.MaxExclusions,
			"items":       str("Subscription ID from this report."),
			"description": "Compare stopping these subscriptions before the next renewal. Nothing is changed."},
		"section": map[string]any{"type": "string", "enum": []string{"subscriptions", "payments", "review", "calendar"},
			"description": "Page through subscriptions (default), the calendar, recorded payments or omitted records. Totals cover the full windows."},
		"month":    str("For calendar only, one YYYY-MM in the forecast. Defaults to this month."),
		"offset":   offset(),
		"revision": str("Use the same section and options with the previous revision and next_offset."),
	})
}

type subscriptionRequest struct {
	subscriptions.Options
	Space    string `json:"space"`
	Section  string `json:"section"`
	Month    string `json:"month"`
	Offset   int    `json:"offset"`
	Revision string `json:"revision"`
}

type subscriptionPage struct {
	subscriptions.Report
	Space    string                  `json:"space"`
	Section  string                  `json:"section"`
	Month    string                  `json:"month,omitempty"`
	Calendar []subscriptions.Renewal `json:"calendar,omitempty"`
	Matches  int                     `json:"matches"`
	Next     int                     `json:"next_offset,omitempty"`
	Revision string                  `json:"revision"`
}

const subscriptionPageSize = 10

var errSubscriptionPage = errors.New("The subscription page is stale or invalid. Start again without offset or revision.")

// Bind a continuation to the entire calculation, including other pages
// and the local day. Hash each projected row separately so the encoder
// never has to buffer the whole board or process private note fields.
func (p subscriptionPage) revision() (string, error) {
	subs, payments, review := p.Subscriptions, p.Payments, p.Review
	p.Subscriptions, p.Payments, p.Review = nil, nil, nil
	h := sha256.New()
	enc := json.NewEncoder(h)
	if err := enc.Encode(p); err != nil {
		return "", err
	}
	for _, row := range subs {
		if err := enc.Encode(row); err != nil {
			return "", err
		}
	}
	for _, row := range payments {
		if err := enc.Encode(row); err != nil {
			return "", err
		}
	}
	for _, row := range review {
		if err := enc.Encode(row); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func runSubscriptionPlan(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a subscriptionRequest
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if !readToolArgs(raw, subscriptionInput(), &a) {
		return nil, subscriptions.ErrOptions
	}
	if a.Section == "" {
		a.Section = "subscriptions"
	}
	if a.Section != "calendar" && a.Month != "" {
		return nil, subscriptions.ErrOptions
	}
	space, err := b.Space(a.Space)
	if err != nil {
		return nil, subscriptions.ErrSchema
	}
	report, err := subscriptions.Plan(space, now, a.Options)
	if err != nil {
		return nil, err
	}
	p := subscriptionPage{Report: report, Space: space.ID, Section: a.Section}
	var calendar []subscriptions.Renewal
	switch a.Section {
	case "subscriptions":
		p.Matches = len(report.Subscriptions)
	case "payments":
		p.Matches = len(report.Payments)
	case "review":
		p.Matches = len(report.Review)
	case "calendar":
		p.Month = a.Month
		if p.Month == "" {
			p.Month = report.From[:7]
		}
		calendar, err = report.Calendar(p.Month)
		if err != nil {
			return nil, err
		}
		p.Matches = len(calendar)
	default:
		return nil, subscriptions.ErrOptions
	}
	p.Revision, err = p.revision()
	if err != nil {
		return nil, err
	}
	if (a.Offset > 0 || a.Revision != "") && a.Revision != p.Revision {
		return nil, errSubscriptionPage
	}
	p.Subscriptions, p.Payments, p.Review = nil, nil, nil
	if a.Offset > 0 && (a.Offset >= p.Matches || a.Offset%subscriptionPageSize != 0) {
		return nil, errSubscriptionPage
	}
	end := min(a.Offset+subscriptionPageSize, p.Matches)
	if end < p.Matches {
		p.Next = end
	}
	switch a.Section {
	case "subscriptions":
		p.Subscriptions = report.Subscriptions[a.Offset:end]
	case "payments":
		p.Payments = report.Payments[a.Offset:end]
	case "review":
		p.Review = report.Review[a.Offset:end]
	case "calendar":
		p.Calendar = calendar[a.Offset:end]
	}
	return p, nil
}
