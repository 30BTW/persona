package runtime

import (
	"context"
	"encoding/json"
	"time"
)

// activityReceipt is shared by all tasks observing the same pull request and
// failing checks. Their local episode clocks can start on different polls.
type activityReceipt struct {
	First     time.Time
	Latest    time.Time
	Owner     string
	Muted     bool
	Filed     bool
	HandedOff bool
	Resolved  bool
}

func (r activityReceipt) Observe(at, recovered time.Time) activityReceipt {
	if r.First.IsZero() || recovered.After(r.Latest) || r.Resolved && at.After(r.Latest) {
		return activityReceipt{First: at, Latest: at}
	}
	if at.After(r.Latest) {
		r.Latest = at
	}
	return r
}

// RouteActivity pins the Inbox row before saving it and the recipient before
// delivery. All callbacks must be idempotent. They run outside transactions.
// The observation claim or the outbox can resume after either callback fails.
func (o Outbox) RouteActivity(ctx context.Context, key string, at, recovered time.Time, owner string, filter bool, confirm func() (bool, error), file func(time.Time) (bool, error), deliver func() error) error {
	var r activityReceipt
	if _, err := o.settings.Setting(ctx, key, &r); err != nil {
		return err
	}
	if at.Before(r.First) || r.Observe(at, recovered).HandedOff {
		return nil
	}
	// A poll that raced the green verification may still report the old
	// failure. Confirm a recurrence before allocating another Inbox row.
	if r.Resolved && !recovered.After(r.Latest) {
		if current, err := confirm(); err != nil || !current {
			return err
		}
	}
	update := func(change func(*activityReceipt)) error {
		return o.updateActivity(ctx, key, at, &r, change)
	}
	if err := update(func(v *activityReceipt) { *v = v.Observe(at, recovered) }); err != nil {
		return err
	}
	if at.Before(r.First) || r.HandedOff {
		return nil
	}
	first := r.First
	muted := r.Muted
	if !r.Filed {
		var err error
		muted, err = file(first)
		if err != nil {
			return err
		}
	}
	if err := update(func(v *activityReceipt) {
		if !first.Equal(v.First) || v.HandedOff {
			return
		}
		if !v.Filed {
			v.Filed, v.Muted = true, muted
		}
		if v.Owner == "" {
			v.Owner = owner
			v.HandedOff = filter && v.Muted
		}
	}); err != nil {
		return err
	}
	if r.HandedOff || !r.First.Equal(first) || owner == "" || r.Owner != owner {
		return nil
	}
	if err := deliver(); err != nil {
		return err
	}
	return update(func(v *activityReceipt) {
		if first.Equal(v.First) {
			v.HandedOff = true
		}
	})
}

// ResolveActivity remembers recovery seen only during dispatch, including
// outbox replay. A delayed verification cannot resolve a newer observation.
func (o Outbox) ResolveActivity(ctx context.Context, key string, at time.Time) error {
	var r activityReceipt
	return o.updateActivity(ctx, key, at, &r, func(v *activityReceipt) {
		if !v.First.IsZero() && !v.Latest.After(at) {
			v.Resolved = true
		}
	})
}

// RecoverActivity records that checks were seen passing at at, for every task observing them.
func (o Outbox) RecoverActivity(ctx context.Context, key string, at time.Time) error {
	_, err := o.settings.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
		var last time.Time
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &last); err != nil {
				return nil, err
			}
		}
		if at.After(last) {
			last = at
		}
		return json.Marshal(last)
	})
	return err
}

// RecoveredActivity is the later of own and the recorded recovery. One recorded after the observation at at says
// nothing of what came before that observation, so it does not count.
func (o Outbox) RecoveredActivity(ctx context.Context, key string, own, at time.Time) (time.Time, error) {
	var last time.Time
	if _, err := o.settings.Setting(ctx, key, &last); err != nil {
		return own, err
	}
	if last.After(own) && last.Before(at) {
		return last, nil
	}
	return own, nil
}

func (o Outbox) updateActivity(ctx context.Context, key string, at time.Time, r *activityReceipt, change func(*activityReceipt)) error {
	raw, err := o.settings.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
		var current activityReceipt
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &current); err != nil {
				return nil, err
			}
		}
		if !at.Before(current.First) {
			change(&current)
		}
		return json.Marshal(current)
	})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, r)
}

// HandedActivity identifies a completed handoff that can absorb a late mirror.
func (o Outbox) HandedActivity(ctx context.Context, key string) (string, time.Time) {
	var r activityReceipt
	if _, err := o.settings.Setting(ctx, key, &r); err != nil || !r.HandedOff || r.Resolved {
		return "", time.Time{}
	}
	return r.Owner, r.First
}
