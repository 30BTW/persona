package reviews

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	WeeklyID     = "weekly-review"
	weeklyMarker = "migrations.weekly_review.v1"
)

type reviewBlob struct {
	Handle string `json:"blob"`
	Bytes  int    `json:"bytes"`
}

type meetingClock struct {
	Review   assistantwire.WeeklyReviewID          `json:"review"`
	At       string                                `json:"at"`
	Reminded bool                                  `json:"reminded,omitempty"`
	Call     wire.AppointmentCallReceipt           `json:"call,omitempty"`
	State    assistantwire.WeeklyReviewMeetingCall `json:"state,omitempty"`
}

func WeeklyBootstrap(priorManager bool, zone *time.Location) extension.BuiltinBootstrap {
	if zone == nil {
		zone = time.UTC
	}
	return extmgr.BuiltinSeed(weeklyMarker, func(ctx context.Context, tx pgx.Tx, row extension.Record, seed *storage.Seed) (bool, error) {
		if row.ID != WeeklyID {
			return false, extension.ErrIdentity
		}
		return importWeekly(ctx, tx, row, seed, priorManager, zone)
	})
}

func importWeekly(ctx context.Context, tx pgx.Tx, row extension.Record, seed *storage.Seed, priorManager bool, zone *time.Location) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT key, CASE WHEN key='assistant' THEN value->'weekly_review' ELSE value END
		FROM settings WHERE value <> 'null' AND (key IN ('assistant','modules','weekly_review.index','weekly_review.schedule',
		'weekly_review.pushed','weekly_review.meeting') OR key ~ '^weekly_review\.(review\.[0-9]{4}-W[0-9]{2}|digest\.[0-9]{4}-[0-9]{2}-[0-9]{2})$')
		ORDER BY key COLLATE "C" DESC FOR SHARE`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var switches db.ModuleSwitch
	var clock meetingClock
	index := assistantwire.WeeklyReviewList{Reviews: []assistantwire.WeeklyReviewSummary{}}
	var bookings []assistantwire.WeeklyReview
	for rows.Next() {
		var key string
		var raw json.RawMessage
		if err := rows.Scan(&key, &raw); err != nil {
			return false, err
		}
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		key = strings.TrimPrefix(key, weeklyReviewKeys)
		kind, suffix, _ := strings.Cut(key, ".")
		switch kind {
		case db.ModulesSettingKey:
			if err := json.Unmarshal(raw, &switches); err != nil {
				return false, err
			}
			continue
		case "assistant":
			var preferences assistantwire.WeeklyReviewSettings
			if err := json.Unmarshal(raw, &preferences); err != nil {
				return false, err
			}
			key = "settings"
		case "index":
			priorManager = true
			continue
		case "meeting":
			if err := json.Unmarshal(raw, &clock); err != nil {
				return false, err
			}
			if clock.Review != "" && !extwire.ValidReviewWeek(clock.Review.String()) {
				return false, errors.New("invalid meeting review")
			}
			priorManager = true
			continue
		case "schedule", "pushed":
			var mark struct {
				Week string `json:"week"`
			}
			if json.Unmarshal(raw, &mark) != nil || !extwire.ValidReviewWeek(mark.Week) {
				return false, fmt.Errorf("invalid %s week", key)
			}
		case "digest":
			if _, err := time.Parse(time.DateOnly, suffix); err != nil {
				continue
			}
			var digest struct {
				Date string `json:"date"`
			}
			if json.Unmarshal(raw, &digest) != nil || digest.Date != suffix {
				return false, fmt.Errorf("invalid digest %s", suffix)
			}
		case "review":
			if !extwire.ValidReviewWeek(suffix) {
				continue
			}
			var review assistantwire.WeeklyReview
			if json.Unmarshal(raw, &review) != nil || review.ID.String() != suffix || !review.State.Valid() {
				return false, fmt.Errorf("invalid historical review %s", suffix)
			}
			index.Reviews = append(index.Reviews, assistantwire.WeeklyReviewSummary{ID: review.ID, State: review.State,
				From: review.From, To: review.To, Version: review.Version, Title: review.Title, UpdatedAt: review.UpdatedAt})
			if review.Meeting != nil && review.Meeting.State == assistantwire.WeeklyReviewMeetingStateBooked {
				bookings = append(bookings, review)
			}
			if len(raw) > storage.ValueMost {
				handle, err := seed.Blob(key, raw)
				if err != nil {
					return false, err
				}
				raw, _ = json.Marshal(reviewBlob{Handle: handle, Bytes: len(raw)})
			}
		default:
			continue
		}
		priorManager = true
		if err := seed.Put(key, raw); err != nil {
			return false, err
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	legacyCall := assistantwire.UrgentCallID(clock.Call)
	clock.Call = ""
	for _, review := range bookings {
		if err := adoptBooking(ctx, tx, row, review, &clock, legacyCall, zone); err != nil {
			return false, err
		}
	}
	if clock.Review != "" {
		raw, _ := json.Marshal(clock)
		if err := seed.Put("meeting", raw); err != nil {
			return false, err
		}
	}
	index.Reviews = index.Reviews[:min(26, len(index.Reviews))]
	raw, _ := json.Marshal(index)
	enabled := (priorManager || slices.Contains(switches.Enabled, WeeklyID)) && !slices.Contains(switches.Disabled, WeeklyID)
	return enabled, seed.Put("index", raw)
}

func adoptBooking(ctx context.Context, tx pgx.Tx, row extension.Record, review assistantwire.WeeklyReview, clock *meetingClock, legacyCall assistantwire.UrgentCallID, zone *time.Location) error {
	var due *time.Time
	var personal bool
	err := tx.QueryRow(ctx, `SELECT due_at, COALESCE(item_type='personal' AND origin='',false) FROM todos
		WHERE id=$1 AND done_at IS NULL FOR UPDATE`, review.Meeting.TodoID).Scan(&due, &personal)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && due == nil {
		return nil
	}
	if err != nil {
		return err
	}
	if !personal || review.State != assistantwire.WeeklyReviewStateReady && review.State != assistantwire.WeeklyReviewStatePreparing {
		return db.ErrAppointmentDenied
	}
	binding := wire.AppointmentBinding(rand.Text())
	_, err = tx.Exec(ctx, `INSERT INTO todo_appointments(installation,installed_at,external_ref,binding,approval_id,todo_id)
		VALUES($1,$2,$3,$4,$5,$6)`, row.StorageKey(), row.InstalledAt, review.ID, binding, rand.Text(), review.Meeting.TodoID)
	if err != nil {
		return err
	}
	at := due.In(zone).Format(time.RFC3339)
	previous, _ := time.Parse(time.RFC3339, clock.At)
	var recorded assistantwire.UrgentCallID
	if clock.Review == review.ID && previous.Equal(due.Truncate(time.Second)) {
		recorded, clock.At = legacyCall, at
	}
	var call assistantwire.UrgentCallID
	var state string
	err = tx.QueryRow(ctx, `SELECT id,state FROM urgent_calls WHERE why=$1 AND matter=$2 AND
		(id=$3 OR (id<>$7 AND ((created_at >= $4 AND created_at < $4 + interval '10 minutes') OR state IN ($5,$6))))
		ORDER BY created_at DESC, id DESC LIMIT 1 FOR UPDATE`, urgentcall.WhyReview, urgentcall.ReviewMatterPrefix+review.ID.String(), recorded, *due,
		urgentcall.CallRinging, urgentcall.CallAnswered, legacyCall).Scan(&call, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		if recorded != "" {
			return db.ErrAppointmentChanged
		}
		return nil
	}
	if err != nil {
		return err
	}
	receipt := wire.AppointmentCallReceipt(rand.Text())
	_, err = tx.Exec(ctx, `INSERT INTO appointment_call_receipts(binding,due_at,approval_id,outcome,receipt,call_id)
		VALUES($1,$2,'','accepted',$3,$4)`, binding, *due, receipt, call)
	if err != nil {
		return err
	}
	if review.ID >= clock.Review {
		if call == recorded && (clock.State == assistantwire.WeeklyReviewMeetingCallMissed || clock.State == assistantwire.WeeklyReviewMeetingCallEnded) {
			clock.Call = receipt
			return nil
		}
		*clock = meetingClock{Review: review.ID, At: at, Reminded: true, Call: receipt, State: assistantwire.WeeklyReviewMeetingCallRinging}
		if state == urgentcall.CallAnswered {
			clock.State = assistantwire.WeeklyReviewMeetingCallAnswered
		}
	}
	return nil
}
