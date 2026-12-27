package subscriptions_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/subscriptions"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var today = time.Date(2028, 1, 31, 0, 30, 0, 0, time.FixedZone("east", 9*3600))

type bills struct {
	base  *kernel.Base
	space *kernel.Space
}

func newBills(t *testing.T, samples bool) bills {
	t.Helper()
	b := &kernel.Base{Format: 1}
	sp, err := templates.Apply(b, "subscription", "", samples, today)
	if err != nil {
		t.Fatal(err)
	}
	return bills{b, sp}
}

func (b bills) add(t *testing.T, typ, title, status string, values map[string]any) string {
	t.Helper()
	e, err := b.space.PutEntity(b.base, kernel.EntityInput{Type: typ, Title: &title, Status: &status, Values: values}, today)
	if err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func (b bills) plan(t *testing.T, options subscriptions.Options) subscriptions.Report {
	t.Helper()
	if err := b.base.Check(); err != nil {
		t.Fatal(err)
	}
	r, err := subscriptions.Plan(b.space, today, options)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMonthlyAnchorSurvivesShortMonths(t *testing.T) {
	b := newBills(t, false)
	b.add(t, "sub", "Cinema", "使用中", map[string]any{"cycle": "月付", "renew": "2028-01-31", "price": 10.01})
	got := b.plan(t, subscriptions.Options{Months: 4})
	if got.From != "2028-01-31" || got.Through != "2028-04-30" || got.Total.Active != "40.04" || got.Total.Renewals != 4 {
		t.Fatal(got)
	}
	want := []string{"2028-01-31", "2028-02-29", "2028-03-31", "2028-04-30"}
	if len(got.Subscriptions) != 1 || !slices.Equal(got.Subscriptions[0].Dates, want) {
		t.Fatal(got.Subscriptions)
	}
}

func TestProjectionSeparatesTrialsAndSelectedSavings(t *testing.T) {
	b := newBills(t, false)
	active := b.add(t, "sub", "Cloud", "使用中", map[string]any{"cycle": "年付", "renew": "2028-02-29", "price": 60.125})
	b.add(t, "sub", "Books", "使用中", map[string]any{"cycle": "月付", "renew": "2028-01-31", "price": 0.1})
	b.add(t, "sub", "Lessons", "试用", map[string]any{"cycle": "月付", "renew": "2028-02-28", "price": 5})
	pending := b.add(t, "sub", "Watch", "待取消", map[string]any{"cycle": "月付", "renew": "2028-03-30", "price": 2})
	b.add(t, "sub", "Old", "已取消", nil)

	got := b.plan(t, subscriptions.Options{Months: 14, Exclude: []string{active, pending}})
	// Two annual bills and fourteen monthly fees. Thirteen trial renewals
	// and twelve pending cancellations count only in the all-renew case.
	total := got.Total
	if total.Active != "121.65" || total.Trial != "65" || total.Pending != "24" || total.All != "210.65" ||
		total.AvoidedActive != "120.25" || total.AvoidedConditional != "24" || total.Remaining != "66.4" || total.Renewals != 41 {
		t.Fatal(total)
	}
	if got.Canceled != 1 || got.PeakMonth != "2029-02" || got.ScenarioPeakMonth != "2028-02" {
		t.Fatal(got)
	}
	if got.Months[1].All != "65.225" || got.Months[13].All != "67.225" ||
		got.Months[0].Remaining != "0.1" || got.Months[13].Remaining != "5.1" {
		t.Fatal(got.Months)
	}
	for _, row := range got.Subscriptions {
		if row.ID == active && (!row.Excluded || !slices.Equal(row.Dates, []string{"2028-02-29", "2029-02-28"})) {
			t.Fatal(row)
		}
	}
	for _, invalid := range [][]string{{"unknown"}, {active, active}, {b.space.Entities[4].ID}} {
		if _, err := subscriptions.Plan(b.space, today, subscriptions.Options{Exclude: invalid}); err == nil {
			t.Errorf("accepted %v", invalid)
		}
	}
}

func (b bills) pay(t *testing.T, id, day string, amount any) string {
	t.Helper()
	return b.add(t, "payment", "Private memo", "", map[string]any{"sub": id, "date": day, "amount": amount})
}

func TestRecordedChargesIncludeRefundsAndFlagUncertainRenewals(t *testing.T) {
	b := newBills(t, false)
	cinema := b.add(t, "sub", "Cinema", "使用中", map[string]any{"cycle": "月付", "price": 10.005, "renew": "2028-01-31"})
	old := b.add(t, "sub", "Retired", "已取消", nil)
	b.pay(t, cinema, "2027-11-30", 100)
	b.pay(t, cinema, "2027-12-01", 9)
	b.pay(t, cinema, "2027-12-01", 9)
	b.pay(t, cinema, "2028-01-31", 10.005)
	b.pay(t, old, "2028-01-02", -12.4)
	b.pay(t, old, "2028-01-15", 0)
	b.pay(t, "", "2028-01-15", 111)
	b.pay(t, old, "2028-02-01", 300)
	b.pay(t, cinema, "", 55)
	b.pay(t, old, "2028-01-26", 0.0001)
	got := b.plan(t, subscriptions.Options{HistoryMonths: 2})
	history := got.History
	if history.From != "2027-12-01" || history.Through != "2028-01-31" || history.Total.Records != 5 ||
		history.Total.Charged != "28.005" || history.Total.Refunded != "12.4" || history.Total.Net != "15.605" ||
		history.Months[0].Net != "18" || history.Months[1].Net != "-2.395" ||
		history.SuspectGroups != 1 || history.SuspectRecords != 2 || history.Omitted != 4 || history.Complete {
		t.Fatal(history)
	}
	if len(got.Payments) != 5 || got.Payments[0].Date != "2028-01-31" || got.Payments[1].State != subscriptions.Canceled ||
		!got.Payments[3].PossibleDuplicate || !got.Payments[4].PossibleDuplicate || !got.Payments[3].DiffersFromPrice {
		t.Fatal(got.Payments)
	}
	if got.Omitted != 1 || got.Complete || got.Total.All != "0" || len(got.Review) != 5 {
		t.Fatal(got)
	}
	seen := map[string]int{}
	for _, r := range got.Review {
		seen[r.Reason]++
	}
	for _, reason := range []string{"charge_on_renewal_date", "missing_payment_date", "future_payment", "missing_subscription", "invalid_amount"} {
		if seen[reason] != 1 {
			t.Fatalf("missing %s in %v", reason, got.Review)
		}
	}
}

func TestEditedBoardRetainsMeaningAndRefusesMixedUnits(t *testing.T) {
	b := newBills(t, false)
	b.add(t, "sub", "Free", "使用中", map[string]any{"price": 0, "cycle": "月付", "renew": "2028-02-28"})
	b.add(t, "sub", "Past", "试用", map[string]any{"price": 4, "cycle": "月付", "renew": "2028-01-30"})
	b.add(t, "sub", "TBD", "待取消", nil)
	b.add(t, "sub", "Lossy", "使用中", map[string]any{"price": 1.0001, "cycle": "月付", "renew": "2028-02-20"})
	b.add(t, "sub", "Missing", "使用中", map[string]any{"price": 10, "renew": "2028-02-20"})
	b.add(t, "sub", "Credit", "使用中", map[string]any{"price": -1, "cycle": "月付", "renew": "2028-02-20"})
	got := b.plan(t, subscriptions.Options{})
	if got.Unit != "元" || got.Complete || got.Omitted != 5 || got.Total.Renewals != 5 || got.PeakMonth != "" || got.Total.Active != "0" || got.Through != "2028-06-30" {
		t.Fatal(got)
	}
	// Exercise user edits after a storage round trip, including the
	// canonical value types restored when the base is checked.
	raw, err := json.Marshal(b.base)
	if err != nil {
		t.Fatal(err)
	}
	var reopened kernel.Base
	if err := json.Unmarshal(raw, &reopened); err != nil {
		t.Fatal(err)
	}
	b = bills{&reopened, reopened.Spaces[0]}
	// Field display names may change without changing the stored meaning.
	for _, typ := range b.space.Types {
		for i, p := range typ.Props {
			if p.Key == "price" {
				typ.Props[i].Name = "Price"
			}
			if p.Key == "cycle" {
				slices.Reverse(typ.Props[i].Options)
			}
		}
	}
	if b.plan(t, subscriptions.Options{Months: 1}).Total.Renewals != 0 {
		t.Fatal("charged an out-of-window renewal")
	}
	for _, typ := range b.space.Types {
		for i, p := range typ.Props {
			if p.Key == "amount" {
				typ.Props[i].Unit = "credits"
			}
		}
	}
	if _, err := subscriptions.Plan(b.space, today, subscriptions.Options{}); err == nil {
		t.Fatal("combined different units")
	}
	if _, err := subscriptions.Plan(&kernel.Space{}, today, subscriptions.Options{}); err == nil {
		t.Fatal("accepted an unrelated board")
	}
	if next := newBills(t, false).plan(t, subscriptions.Options{}); next.Unit != "元" {
		t.Fatal("edited fields leaked into another space")
	}
}

func TestShippedTemplateAndExactLimits(t *testing.T) {
	b := newBills(t, true)
	got := b.plan(t, subscriptions.Options{Months: 12})
	// Jan 31 creation puts the three monthly anchors in February,
	// eleven occurrences each. The next annual bill is in January.
	if got.Total.Active != "275" || got.Total.Trial != "330" || got.Total.Pending != "2189" ||
		got.History.Total.Net != "537" || got.Canceled != 1 || !got.History.Complete || !got.Complete {
		t.Fatal(got.Total, got.History)
	}
	b = newBills(t, false)
	id := b.add(t, "sub", "Large", "使用中", map[string]any{"cycle": "月付", "renew": "2028-01-31", "price": 999999999.999})
	b.pay(t, id, "2028-01-01", -0.001)
	b.pay(t, id, "2028-01-02", -0.001)
	b.pay(t, id, "2028-01-03", 0.001)
	b.pay(t, id, "2028-01-03", 0.001)
	b.pay(t, id, "2028-01-03", 0.001)
	b.pay(t, id, "2028-01-04", -1000000000)
	got = b.plan(t, subscriptions.Options{Months: 24, Exclude: []string{id}})
	if got.Total.Active != "23999999999.976" || got.Total.Remaining != "0" || got.ScenarioPeakMonth != "" ||
		got.History.Total.Net != "0.001" || got.History.SuspectGroups != 1 || got.History.SuspectRecords != 3 ||
		got.History.Omitted != 1 || got.History.DifferentCharges != 3 {
		t.Fatal(got.Total, got.History)
	}
}
