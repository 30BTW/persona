package subscriptions

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const MaxHistoryMonths = 12

type Recorded struct {
	Month    string `json:"month,omitempty"`
	Records  int    `json:"records"`
	Charged  string `json:"charged"`
	Refunded string `json:"refunded"`
	Net      string `json:"net"`
}

type History struct {
	From             string     `json:"from"`
	Through          string     `json:"through"`
	Total            Recorded   `json:"total"`
	Months           []Recorded `json:"months"`
	DifferentCharges int        `json:"charges_different_from_current_price"`
	SuspectGroups    int        `json:"possible_duplicate_groups"`
	SuspectRecords   int        `json:"possible_duplicate_records"`
	Omitted          int        `json:"omitted"`
	Complete         bool       `json:"complete"`
}

type Payment struct {
	ID                string `json:"id"`
	SubscriptionID    string `json:"subscription_id"`
	Subscription      string `json:"subscription"`
	State             State  `json:"current_state"`
	Date              string `json:"date"`
	Amount            string `json:"amount"`
	PossibleDuplicate bool   `json:"possible_duplicate"`
	DiffersFromPrice  bool   `json:"charge_differs_from_current_price"`
}

type tally struct {
	count             int
	charged, refunded amount
}

func (t *tally) add(value amount) {
	t.count++
	if value < 0 {
		t.refunded -= value
	} else {
		t.charged += value
	}
}

func (t tally) recorded(month string) Recorded {
	return Recorded{Month: month, Records: t.count, Charged: t.charged.text(),
		Refunded: t.refunded.text(), Net: (t.charged - t.refunded).text()}
}

type paymentKey struct {
	id, day string
	value   amount
}

func (h History) check(sub *kernel.Entity, day string, valueOK bool) string {
	switch {
	case day == "":
		return "missing_payment_date"
	case day > h.Through:
		return "future_payment"
	case sub == nil:
		return "missing_subscription"
	case !valueOK:
		return "invalid_amount"
	}
	return ""
}

// Keep both records in a possible duplicate group. The report describes
// what was recorded and cannot know whether the provider billed twice.
func (r *Report) history(space *kernel.Space, first time.Time, months int) (map[string]bool, map[string]tally) {
	start := first.AddDate(0, 1-months, 0)
	h := History{From: start.Format(time.DateOnly), Through: r.From}
	byID := make(map[string]*kernel.Entity)
	for _, e := range space.Entities {
		if e.Type == "sub" {
			byID[e.ID] = e
		}
	}
	var total tally
	monthly := make([]tally, months)
	bySub := map[string]tally{}
	counts := map[paymentKey]int{}
	overlaps := map[string]bool{}
	for _, e := range space.Entities {
		if e.Type != "payment" {
			continue
		}
		day, _ := e.Values["date"].(string)
		if day != "" && day < h.From {
			continue
		}
		links, _ := e.Values["sub"].([]string)
		var sub *kernel.Entity
		if len(links) == 1 {
			sub = byID[links[0]]
		}
		value, ok := parseAmount(e.Values["amount"])
		// A positive charge on the next renewal could already cover it.
		// Don't advance the anchor from a payment or count the bill twice.
		if sub != nil && day != "" && day == sub.Values["renew"] && (value > 0 || !ok) {
			overlaps[sub.ID] = true
		}
		if reason := h.check(sub, day, ok); reason != "" {
			h.Omitted++
			r.Review = append(r.Review, Issue{ID: e.ID, Kind: "payment", Reason: reason, Date: day})
			continue
		}
		date, _ := time.Parse(time.DateOnly, day) // checked by the kernel
		index := (date.Year()-start.Year())*12 + int(date.Month()-start.Month())
		monthly[index].add(value)
		total.add(value)
		t := bySub[sub.ID]
		t.add(value)
		bySub[sub.ID] = t
		price, valid := parseAmount(sub.Values["price"])
		row := Payment{ID: e.ID, SubscriptionID: sub.ID, Subscription: sub.Title, State: states[sub.Status],
			Date: day, Amount: value.text(), DiffersFromPrice: value > 0 && valid && price >= 0 && value != price}
		if row.DiffersFromPrice {
			h.DifferentCharges++
		}
		key := paymentKey{sub.ID, day, value}
		if i, found := counts[key]; found {
			if !r.Payments[i].PossibleDuplicate {
				h.SuspectGroups++
				h.SuspectRecords++
				r.Payments[i].PossibleDuplicate = true
			}
			row.PossibleDuplicate = true
			h.SuspectRecords++
		} else {
			counts[key] = len(r.Payments)
		}
		r.Payments = append(r.Payments, row)
	}
	for i, t := range monthly {
		h.Months = append(h.Months, t.recorded(start.AddDate(0, i, 0).Format("2006-01")))
	}
	h.Total = total.recorded("")
	h.Complete = h.Omitted == 0
	r.History = h
	slices.SortFunc(r.Payments, func(a, b Payment) int {
		return cmp.Or(cmp.Compare(b.Date, a.Date), cmp.Compare(a.ID, b.ID))
	})
	return overlaps, bySub
}
