package subscriptions

import (
	"cmp"
	"slices"
	"time"
)

type Projection struct {
	Month              string `json:"month,omitempty"`
	Renewals           int    `json:"renewals"`
	Active             string `json:"active"`
	Trial              string `json:"trial"`
	Pending            string `json:"pending_cancellation"`
	All                string `json:"if_all_renew"`
	AvoidedActive      string `json:"avoided_active"`
	AvoidedConditional string `json:"avoided_conditional"`
	Remaining          string `json:"if_others_renew"`
}

type bucket struct {
	renewals                          int
	active, trial, pending            amount
	avoidedActive, avoidedConditional amount
}

func (b *bucket) add(state State, price amount, exclude bool) {
	b.renewals++
	switch state {
	case Active:
		b.active += price
	case Trial:
		b.trial += price
	case Pending:
		b.pending += price
	}
	if exclude {
		if state == Active {
			b.avoidedActive += price
		} else {
			b.avoidedConditional += price
		}
	}
}

func (b bucket) all() amount       { return b.active + b.trial + b.pending }
func (b bucket) remaining() amount { return b.all() - b.avoidedActive - b.avoidedConditional }

func (b bucket) projection(month string) Projection {
	return Projection{Month: month, Renewals: b.renewals, Active: b.active.text(), Trial: b.trial.text(),
		Pending: b.pending.text(), All: b.all().text(), AvoidedActive: b.avoidedActive.text(),
		AvoidedConditional: b.avoidedConditional.text(), Remaining: b.remaining().text()}
}

type calendar struct {
	first  time.Time
	months []bucket
	total  bucket
}

// Always use the original day as the anchor. Adding one month to the
// previous occurrence would drift after February or skip it altogether.
func (c *calendar) project(sub *Subscription, anchor time.Time, price amount, step int) {
	start := 12*(anchor.Year()-c.first.Year()) + int(anchor.Month()-c.first.Month())
	for i := start; i < len(c.months); i += step {
		first := c.first.AddDate(0, i, 0)
		day := min(anchor.Day(), first.AddDate(0, 1, -1).Day())
		sub.Dates = append(sub.Dates, first.AddDate(0, 0, day-1).Format(time.DateOnly))
		c.months[i].add(sub.State, price, sub.Excluded)
		c.total.add(sub.State, price, sub.Excluded)
	}
	sub.Cost = (price * amount(len(sub.Dates))).text()
}

func (c *calendar) summarize(r *Report) {
	var peak, other amount
	for i, b := range c.months {
		month := c.first.AddDate(0, i, 0).Format("2006-01")
		r.Months = append(r.Months, b.projection(month))
		if b.all() > peak {
			peak, r.PeakMonth = b.all(), month
		}
		if b.remaining() > other {
			other, r.ScenarioPeakMonth = b.remaining(), month
		}
	}
	r.Total = c.total.projection("")
}

type Renewal struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	State    State  `json:"state"`
	Date     string `json:"date"`
	Price    string `json:"price"`
	Excluded bool   `json:"excluded"`
}

// Calendar orders one month's renewals by civil date. A subscription can
// appear at most once, even if two original anchors fall on the same day.
func (r Report) Calendar(month string) ([]Renewal, error) {
	if len(r.From) < 7 || len(r.Through) < 7 || len(month) != len("2006-01") || month < r.From[:7] || month > r.Through[:7] {
		return nil, ErrOptions
	}
	if _, err := time.Parse("2006-01", month); err != nil {
		return nil, ErrOptions
	}
	var rows []Renewal
	for _, sub := range r.Subscriptions {
		for _, day := range sub.Dates {
			if day[:7] == month {
				rows = append(rows, Renewal{ID: sub.ID, Title: sub.Title, State: sub.State, Date: day, Price: sub.Price, Excluded: sub.Excluded})
				break
			}
		}
	}
	slices.SortFunc(rows, func(a, b Renewal) int {
		return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(a.ID, b.ID))
	})
	return rows, nil
}
