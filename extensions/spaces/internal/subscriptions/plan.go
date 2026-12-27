// Package subscriptions projects the user's recorded renewal dates in a
// Spaces subscription board. It has no storage or provider connection.
package subscriptions

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const (
	MaxMonths     = 24
	MaxExclusions = 32
)

type Options struct {
	Months        int      `json:"months,omitempty"`
	HistoryMonths int      `json:"history_months,omitempty"`
	Exclude       []string `json:"exclude,omitempty"`
}

type State string

const (
	Active   State = "active"
	Trial    State = "trial"
	Pending  State = "pending_cancellation"
	Canceled State = "canceled"
)

// These are the actual stored enum values in templates/subscription.json.
// Two stages are both Doing. Never infer cancellation intent from their order.
var states = map[string]State{"使用中": Active, "试用": Trial, "待取消": Pending, "已取消": Canceled}
var intervals = map[string]int{"月付": 1, "年付": 12}

type Subscription struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	State    State    `json:"state"`
	Price    string   `json:"price"`
	Interval int      `json:"interval_months"`
	Next     string   `json:"next_renewal"`
	Dates    []string `json:"dates"`
	Cost     string   `json:"projected"`
	Recorded Recorded `json:"recorded"`
	Excluded bool     `json:"excluded"`
}

type Issue struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
	Date   string `json:"date,omitempty"`
	Title  string `json:"title,omitempty"`
}

type Report struct {
	History           History        `json:"history"`
	Payments          []Payment      `json:"payments,omitempty"`
	Review            []Issue        `json:"review,omitempty"`
	Omitted           int            `json:"omitted"`
	Complete          bool           `json:"complete"`
	Unit              string         `json:"unit"`
	From              string         `json:"from"`
	Through           string         `json:"through"`
	Canceled          int            `json:"canceled"`
	Total             Projection     `json:"total"`
	Months            []Projection   `json:"months"`
	PeakMonth         string         `json:"peak_month,omitempty"`
	ScenarioPeakMonth string         `json:"scenario_peak_month,omitempty"`
	Subscriptions     []Subscription `json:"subscriptions,omitempty"`
}

var (
	ErrOptions    = errors.New("Check the subscription report options and request a new first page.")
	ErrExclusions = errors.New("Choose distinct subscription IDs with valid upcoming renewals in this space.")
)

// Plan reads a checked Space from the kernel. The supplied clock sets
// the civil day. A zero month count selects the corresponding default.
func Plan(space *kernel.Space, now time.Time, o Options) (Report, error) {
	if o.Months == 0 {
		o.Months = 6
	}
	if o.HistoryMonths == 0 {
		o.HistoryMonths = 3
	}
	if o.HistoryMonths < 1 || o.HistoryMonths > MaxHistoryMonths || o.Months < 1 || o.Months > MaxMonths || len(o.Exclude) > MaxExclusions {
		return Report{}, ErrOptions
	}
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	end := first.AddDate(0, o.Months, -1)
	if first.AddDate(0, 1-o.HistoryMonths, 0).Year() < 1 || end.Year() > 9999 {
		return Report{}, ErrOptions
	}
	unit, err := sharedUnit(space)
	if err != nil {
		return Report{}, err
	}
	r := Report{Unit: unit, From: now.Format(time.DateOnly), Through: end.Format(time.DateOnly)}
	selected := map[string]bool{}
	for _, id := range o.Exclude {
		if selected[id] {
			return Report{}, ErrExclusions
		}
		selected[id] = true
	}
	overlap, recorded := r.history(space, first, o.HistoryMonths)
	c := calendar{first: first, months: make([]bucket, o.Months)}
	for _, e := range space.Entities {
		if e.Type != "sub" {
			continue
		}
		state := states[e.Status]
		if state == Canceled {
			r.Canceled++
			continue
		}
		renew, _ := e.Values["renew"].(string)
		cycle, _ := e.Values["cycle"].(string)
		anchor, err := time.Parse(time.DateOnly, renew)
		price, ok := parseAmount(e.Values["price"])
		step := intervals[cycle]
		var reason string
		switch {
		case state == "":
			reason = "unknown_status"
		case err != nil:
			reason = "missing_renewal"
		case renew < r.From:
			reason = "past_renewal"
		case step == 0:
			reason = "unsupported_cycle"
		case !ok || price < 0:
			reason = "invalid_price"
		case overlap[e.ID]:
			reason = "charge_on_renewal_date"
		}
		if reason != "" {
			r.Omitted++
			r.Review = append(r.Review, Issue{ID: e.ID, Kind: "subscription", Title: e.Title, Date: renew, Reason: reason})
			continue
		}
		sub := Subscription{ID: e.ID, Title: e.Title, State: state, Next: renew,
			Price: price.text(), Interval: step, Dates: []string{},
			Recorded: recorded[e.ID].recorded(""), Excluded: selected[e.ID]}
		c.project(&sub, anchor, price, step)
		delete(selected, e.ID)
		r.Subscriptions = append(r.Subscriptions, sub)
	}
	if len(selected) != 0 {
		return Report{}, ErrExclusions
	}
	slices.SortFunc(r.Subscriptions, func(a, b Subscription) int {
		return cmp.Or(cmp.Compare(a.Next, b.Next), cmp.Compare(a.ID, b.ID))
	})
	r.Complete = r.Omitted == 0
	c.summarize(&r)
	return r, nil
}
