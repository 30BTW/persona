package weeklyreview

import (
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMeetingClockDoesNotBypassPendingManualCallApproval(t *testing.T) {
	t.Run("due window does not fire automatic ring or notification", func(t *testing.T) {
		fixture := bookedWeek(t)
		fixture.now = func() time.Time { return friday.Add(time.Minute) }

		autoRings := 0
		manualRings := 0
		answer(fixture.host, "appointments.ring", func(req wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
			if req.Mode == wire.AppointmentRingModeAutomatic {
				autoRings++
				return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomeAccepted, Receipt: "auto-bypass"}, nil
			}
			manualRings++
			return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomePending, ApprovalID: "appr-manual"}, nil
		})

		// Owner initiates a manual call whose approval is pending.
		fixture.send(t, "POST", meetingPath, `{"choice":"call"}`, 409)

		// Next meetingLoop tick must stay pending without falling through to an automatic ring.
		err := fixture.meetingClock(t.Context())
		if autoRings != 0 {
			t.Fatalf("meetingClock fired %d automatic ring(s) while manual approval was pending", autoRings)
		}
		if !errors.Is(err, errPending) {
			t.Fatalf("meetingClock error = %v, want errPending", err)
		}
		if manualRings < 2 {
			t.Fatalf("manualRings = %d, want at least 2 (initial + clock poll)", manualRings)
		}
		if len(fixture.pushes) != 0 {
			t.Fatalf("meetingClock sent %d push(es) while manual approval was pending", len(fixture.pushes))
		}
		var clock meetingRecord
		_, err = fixture.read(t.Context(), meetingKey, &clock)
		must(t, err)
		if clock.Manual != "appr-manual" || clock.State != (reviewMeetingCall{}) {
			t.Fatalf("meeting clock corrupted while manual approval pending: %+v", clock)
		}
	})

	t.Run("pre-due reminder window does not push reminder while manual call pending", func(t *testing.T) {
		fixture := bookedWeek(t)
		fixture.now = func() time.Time { return friday.Add(-2 * time.Minute) }

		answer(fixture.host, "appointments.ring", func(req wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
			if req.Mode != wire.AppointmentRingModeManual {
				t.Errorf("unexpected ring mode %q while manual approval pending", req.Mode)
			}
			return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomePending, ApprovalID: "appr-manual-early"}, nil
		})

		fixture.send(t, "POST", meetingPath, `{"choice":"call"}`, 409)

		err := fixture.meetingClock(t.Context())
		if len(fixture.pushes) != 0 {
			t.Fatalf("meetingClock sent %d reminder push(es) while manual approval was pending", len(fixture.pushes))
		}
		if !errors.Is(err, errPending) {
			t.Fatalf("meetingClock error = %v, want errPending", err)
		}
		var clock meetingRecord
		_, err = fixture.read(t.Context(), meetingKey, &clock)
		must(t, err)
		if clock.Reminded || clock.Manual != "appr-manual-early" {
			t.Fatalf("meeting clock = %+v, want Reminded=false Manual=appr-manual-early", clock)
		}
	})
}

func TestMeetingClockFollowsPreviousWeekBookedAndActiveCall(t *testing.T) {
	// Book W49 for Monday 10:00, then create newer W50 (preparing, no meeting).
	// meetingClock must still remind, ring, and finish W49's booked meeting.
	meetingAt := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	now := meetingAt.Add(-3 * time.Minute)
	fixture := testService(t, now)
	fixture.now = func() time.Time { return now }
	ctx := t.Context()

	w49 := sampleReview()
	w49.Meeting = &reviewMeeting{State: reviewMeetingStateBooked, Reference: "ref-w49", At: stamp(meetingAt, time.UTC), Minutes: meetingMinutes}
	must(t, fixture.saveReview(ctx, storedReview{reviewData: w49}))
	must(t, fixture.save(ctx, meetingKey, meetingRecord{Week: w49.ID, At: stamp(meetingAt, time.UTC)}, ""))

	// Start newer week W50 so index.Reviews[0] is W50 while W49's meeting is still upcoming.
	_, err := fixture.begin(ctx, meetingAt.Add(-10*time.Minute), false)
	must(t, err)

	callState := wire.AppointmentCallStateRinging
	rings, finished := 0, 0
	answer(fixture.host, "appointments.availability", func(query wire.AppointmentQuery) (wire.AppointmentAvailability, error) {
		if query.ExternalRef == "ref-w49" {
			return wire.AppointmentAvailability{
				Timezone: "UTC",
				Booking:  wire.AppointmentBooking{ExternalRef: "ref-w49", State: wire.AppointmentStateBooked, Binding: "owned", DueAt: meetingAt},
			}, nil
		}
		return wire.AppointmentAvailability{Timezone: "UTC", Booking: wire.AppointmentBooking{State: wire.AppointmentStateAbsent}}, nil
	})
	answer(fixture.host, "appointments.ring", func(req wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
		if req.Occurrence.NavigationRef != "2026-W49" {
			t.Errorf("rung wrong week: %+v", req.Occurrence)
		}
		rings++
		return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomeAccepted, Receipt: "rcpt-w49"}, nil
	})
	answer(fixture.host, "appointments.status", func(req wire.AppointmentStatusParams) (wire.AppointmentCallStatus, error) {
		return wire.AppointmentCallStatus{Found: true, State: callState}, nil
	})
	answer(fixture.host, "appointments.finish", func(req wire.AppointmentOccurrence) (wire.AppointmentBooking, error) {
		if req.NavigationRef != "2026-W49" {
			t.Errorf("finished wrong week: %+v", req)
		}
		finished++
		return wire.AppointmentBooking{State: wire.AppointmentStateDone}, nil
	})

	// 3 minutes before W49's meeting: must send W49 reminder.
	must(t, fixture.meetingClock(ctx))
	fixture.checkPush(t, "remind:2026-W49:2026-12-07T10:00:00Z", "P2")

	// At meeting time: must ring W49.
	now = meetingAt
	must(t, fixture.meetingClock(ctx))
	if rings != 1 {
		t.Fatalf("rings = %d, want 1", rings)
	}

	// Call ends: must finish W49's appointment.
	callState = wire.AppointmentCallStateEnded
	must(t, fixture.meetingClock(ctx))
	if finished != 1 {
		t.Fatalf("finished = %d, want 1", finished)
	}
}

func TestManualCallApprovalPendingPersistedForPolling(t *testing.T) {
	fixture := bookedWeek(t)
	ctx := t.Context()
	calls := 0
	answer(fixture.host, "appointments.ring", func(req wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
		calls++
		if req.ApprovalID != "appr-direct" {
			t.Errorf("call %d approval = %q, want appr-direct", calls, req.ApprovalID)
		}
		if calls == 1 {
			return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomePending, ApprovalID: "appr-direct"}, nil
		}
		return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomeAccepted, Receipt: "rcpt-direct"}, nil
	})

	fixture.send(t, "POST", meetingPath, `{"choice":"call","approval_id":"appr-direct"}`, 409)
	var clock meetingRecord
	_, err := fixture.read(ctx, meetingKey, &clock)
	must(t, err)
	if clock.Manual != "appr-direct" {
		t.Fatalf("pending manual approval not persisted: %+v", clock)
	}

	// Next meetingClock tick must redeem the persisted approval.
	must(t, fixture.meetingClock(ctx))
	clock = meetingRecord{}
	_, err = fixture.read(ctx, meetingKey, &clock)
	must(t, err)
	if clock.Call != "rcpt-direct" || clock.State != reviewMeetingCallRinging || clock.Manual != "" {
		t.Fatalf("meetingClock did not redeem persisted manual approval: %+v", clock)
	}
}

func TestWeekOfPreservesReviewIDAcrossTimezones(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	must(t, err)
	// Review 2026-W49 ended Sunday 23:00Z, which is Monday 07:00 (W50) in Asia/Shanghai.
	rev := reviewData{ID: weekID("2026-W49"), From: "2026-11-30T00:00:00Z", To: "2026-12-06T23:00:00Z"}
	if got := weekOf(rev, shanghai); got != 49 {
		t.Fatalf("weekOf(2026-W49, Asia/Shanghai) = %d, want 49", got)
	}
	// Missing To still resolves week from valid ID.
	if got := weekOf(reviewData{ID: weekID("2026-W53")}, time.UTC); got != 53 {
		t.Fatalf("weekOf(2026-W53 without To) = %d, want 53", got)
	}
}

// Multi-seed state-machine model test verifying meetingClock and callNow invariants across
// cross-week rollover, pending manual approvals, terminal denials, and call completion/missed flows.
func TestMeetingClockStateMachineModel(t *testing.T) {
	const seeds = 16
	var crossWeekFollowed, manualPendingAccepted, manualPendingDenied, autoEnded, autoMissed int
	for seed := range seeds {
		r := rand.New(rand.NewPCG(uint64(5101+seed), uint64(2901+seed)))
		meetingAt := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
		now := meetingAt.Add(-6 * time.Minute)
		fixture := testService(t, now)
		fixture.now = func() time.Time { return now }
		ctx := t.Context()

		w49 := sampleReview()
		w49.Meeting = &reviewMeeting{State: reviewMeetingStateBooked, Reference: "ref-w49", At: stamp(meetingAt, time.UTC), Minutes: meetingMinutes}
		must(t, fixture.saveReview(ctx, storedReview{reviewData: w49}))
		must(t, fixture.save(ctx, meetingKey, meetingRecord{Week: w49.ID, At: stamp(meetingAt, time.UTC)}, ""))

		mode := seed % 4 // 0: cross-week auto->ended, 1: cross-week auto->missed, 2: manual pending->accepted, 3: manual pending->denied then auto
		rolledOver := mode == 0 || mode == 1 || r.IntN(2) == 0
		if rolledOver && mode < 2 {
			_, err := fixture.begin(ctx, meetingAt.Add(-10*time.Minute), false)
			must(t, err)
		}

		var (
			callState    = wire.AppointmentCallStateRinging
			ringBehavior = "accept"
			autoRings    = 0
			manualRings  = 0
			finished     = 0
			pendingLeft  = 1
		)
		if mode == 2 || mode == 3 {
			ringBehavior = "manual_pending"
		}
		answer(fixture.host, "appointments.availability", func(query wire.AppointmentQuery) (wire.AppointmentAvailability, error) {
			if query.ExternalRef == "ref-w49" {
				return wire.AppointmentAvailability{
					Timezone: "UTC",
					Booking:  wire.AppointmentBooking{ExternalRef: "ref-w49", State: wire.AppointmentStateBooked, Binding: "owned", DueAt: meetingAt},
				}, nil
			}
			return wire.AppointmentAvailability{Timezone: "UTC", Booking: wire.AppointmentBooking{State: wire.AppointmentStateAbsent}}, nil
		})
		answer(fixture.host, "appointments.ring", func(req wire.AppointmentRingParams) (wire.AppointmentRingResult, error) {
			if req.Mode == wire.AppointmentRingModeAutomatic {
				autoRings++
				return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomeAccepted, Receipt: "rcpt-auto"}, nil
			}
			manualRings++
			if ringBehavior == "manual_pending" && pendingLeft > 0 {
				pendingLeft--
				return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomePending, ApprovalID: "appr-model"}, nil
			}
			if mode == 3 {
				return wire.AppointmentRingResult{}, &ext.Error{Code: "permission_denied"}
			}
			return wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomeAccepted, Receipt: "rcpt-manual"}, nil
		})
		answer(fixture.host, "appointments.status", func(req wire.AppointmentStatusParams) (wire.AppointmentCallStatus, error) {
			return wire.AppointmentCallStatus{Found: true, State: callState}, nil
		})
		answer(fixture.host, "appointments.finish", func(req wire.AppointmentOccurrence) (wire.AppointmentBooking, error) {
			finished++
			return wire.AppointmentBooking{State: wire.AppointmentStateDone}, nil
		})

		switch mode {
		case 0, 1:
			// Pre-reminder window: no push.
			must(t, fixture.meetingClock(ctx))
			if len(fixture.pushes) != 0 {
				t.Fatalf("seed %d: premature push", seed)
			}
			// Reminder window: exactly one reminder even across repeated ticks.
			now = meetingAt.Add(-3 * time.Minute)
			must(t, fixture.meetingClock(ctx))
			must(t, fixture.meetingClock(ctx))
			fixture.checkPush(t, "remind:2026-W49:2026-12-07T10:00:00Z", "P2")
			if len(fixture.pushes) != 0 {
				t.Fatalf("seed %d: duplicate reminder", seed)
			}
			// Due time: automatic ring admitted once.
			now = meetingAt.Add(time.Duration(r.IntN(5)) * time.Minute)
			must(t, fixture.meetingClock(ctx))
			must(t, fixture.meetingClock(ctx))
			if autoRings != 1 {
				t.Fatalf("seed %d: autoRings=%d want 1", seed, autoRings)
			}
			crossWeekFollowed++
			if mode == 0 {
				callState = wire.AppointmentCallStateEnded
				must(t, fixture.meetingClock(ctx))
				if finished != 1 {
					t.Fatalf("seed %d: finished=%d want 1", seed, finished)
				}
				autoEnded++
			} else {
				callState = wire.AppointmentCallStateMissed
				must(t, fixture.meetingClock(ctx))
				fixture.checkPush(t, "missed:2026-W49:2026-12-07T10:00:00Z", "P1")
				autoMissed++
			}
		case 2:
			now = meetingAt.Add(-2 * time.Minute)
			_, err := fixture.pick(ctx, w49.ID, reviewMeetingPick{Choice: reviewMeetingChoiceCall, Approval: "appr-model"})
			if !errors.Is(err, errPending) {
				t.Fatalf("seed %d: pick err=%v want errPending", seed, err)
			}
			// Roll over to W50 while manual approval is still pending; meetingClock must still redeem W49.
			if rolledOver {
				_, err = fixture.begin(ctx, meetingAt.Add(-time.Minute), false)
				must(t, err)
			}
			now = meetingAt.Add(time.Minute)
			must(t, fixture.meetingClock(ctx))
			if autoRings != 0 || manualRings != 2 {
				t.Fatalf("seed %d: auto=%d manual=%d", seed, autoRings, manualRings)
			}
			var clock meetingRecord
			_, err = fixture.read(ctx, meetingKey, &clock)
			must(t, err)
			if clock.Manual != "" || clock.Call != "rcpt-manual" || !clock.on() {
				t.Fatalf("seed %d: clock=%+v", seed, clock)
			}
			manualPendingAccepted++
		case 3:
			now = meetingAt.Add(time.Minute)
			_, err := fixture.pick(ctx, w49.ID, reviewMeetingPick{Choice: reviewMeetingChoiceCall, Approval: "appr-model"})
			if !errors.Is(err, errPending) {
				t.Fatalf("seed %d: pick err=%v want errPending", seed, err)
			}
			// Next tick encounters terminal permission_denied: must clear Manual and not auto-ring in same tick.
			err = fixture.meetingClock(ctx)
			if rpcCode(err) != "permission_denied" || autoRings != 0 {
				t.Fatalf("seed %d: err=%v autoRings=%d", seed, err, autoRings)
			}
			var clock meetingRecord
			_, err = fixture.read(ctx, meetingKey, &clock)
			must(t, err)
			if clock.Manual != "" {
				t.Fatalf("seed %d: denied approval not cleared: %+v", seed, clock)
			}
			manualPendingDenied++
		}
	}
	if crossWeekFollowed < 4 || manualPendingAccepted < 4 || manualPendingDenied < 4 || autoEnded < 4 || autoMissed < 4 {
		t.Fatalf("insufficient FSM coverage: cross=%d accepted=%d denied=%d ended=%d missed=%d",
			crossWeekFollowed, manualPendingAccepted, manualPendingDenied, autoEnded, autoMissed)
	}
}
