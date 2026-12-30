package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// Records of versions that kept one receipt per list of failing checks. They are only read, at the first look at a
// commit, so that what those versions announced is not announced again. Remove this file once no commit from before the
// per-commit ledger is open any more.

// Takeover is what earlier versions announced of a commit.
type Takeover struct {
	told  map[string]string // check: the task that was told
	rowed []string
	row   string // the cursor of an item that may be filed already
}

func (t Takeover) apply(l *activityLedger, f *Failure) {
	if len(t.told)+len(t.rowed) > 0 {
		l.Taken = f.at.Add(-1)
		if !l.Taken.After(f.passed) {
			return // it passed since
		}
		for c, to := range t.told {
			l.tell([]string{c}, l.Taken, to)
		}
		l.mark(&l.Rowed, t.rowed, l.Taken)
	}
	if t.row != "" {
		f.row = t.row
	}
}

// EarlierActivity reads those records for the commit head of url, now failing as id (an event identity without its
// time). receipt is the key an identity's receipt had, and row the cursor of its item.
func (o Outbox) EarlierActivity(ctx context.Context, url, head, id string, receipt func(id string) string, row func(key string, first time.Time) string) (t Takeover, err error) {
	type old struct {
		First                   time.Time
		Muted, Filed, HandedOff bool
	}
	read := func(id string) (r old, err error) {
		_, err = o.settings.Setting(ctx, receipt(id), &r)
		return r, err
	}
	t.told = map[string]string{}
	rows, err := o.settings.SettingsPrefix(ctx, prefix)
	if err != nil {
		return t, err
	}
	for _, raw := range rows {
		var d deliveries
		if err := json.Unmarshal(raw, &d); err != nil {
			return t, err
		}
		for _, e := range d {
			var round []string // to-do, PR, head, kind, event
			if e.Key.purpose != PREvent() || json.Unmarshal([]byte(e.Key.round), &round) != nil || len(round) != 5 ||
				round[1] != url || round[2] != head || round[3] != "ci_failure" {
				continue
			}
			sent, _ := CutActivityTime(round[4])
			for _, c := range ActivityChecks(sent) {
				t.told[c] = round[0]
			}
			if r, err := read(sent); err != nil {
				return t, err
			} else if r.Filed {
				t.rowed = append(t.rowed, ActivityChecks(sent)...)
			}
		}
	}
	r, err := read(id)
	switch {
	case err != nil || r.First.IsZero():
		return t, err
	case r.Filed:
		t.rowed = append(t.rowed, ActivityChecks(id)...)
		if r.HandedOff && r.Muted { // one handed over without a message was thrown away unsent
			for _, c := range ActivityChecks(id) {
				t.told[c] = ""
			}
		}
	default:
		t.row = row(receipt(id), r.First)
	}
	return t, nil
}

// ActivityChecks are the failing checks an event identity names.
func ActivityChecks(id string) []string {
	if list, ok := strings.CutPrefix(id, "checks:"); ok {
		return strings.Split(list, ",")
	}
	return []string{id}
}

// CutActivityTime splits the time off an event identity, zero when it has none.
func CutActivityTime(id string) (string, time.Time) {
	if i := strings.LastIndex(id, "#"); i >= 0 {
		if at, err := time.Parse(time.RFC3339Nano, id[i+1:]); err == nil {
			return id[:i], at
		}
	}
	return id, time.Time{}
}
