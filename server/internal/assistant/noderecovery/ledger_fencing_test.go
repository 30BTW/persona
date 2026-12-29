package noderecovery

import (
	"context"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestLedgerStaleMarkSweptDoesNotClearNewerPendingSweepOrRegressBoot(t *testing.T) {
	ctx := context.Background()
	st := newMemSettingStore()
	base := time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC)
	boot0 := base.Add(-2 * time.Hour).Unix()

	var l Ledger
	l.Hydrate(ctx, func(s string) string { return s }, st.load, nil)
	if _, _, sweep, _ := l.RecordConnect(ctx, "nas", base, base, boot0, 10*time.Minute, st.save, nil); sweep {
		t.Fatal("initial connect must not sweep")
	}

	// Sweep 1 starts after a 15-minute outage on connection C1.
	conn1 := base.Add(15 * time.Minute)
	if _, _, sweep1, _ := l.RecordConnect(ctx, "nas", conn1, conn1, boot0, 10*time.Minute, st.save, nil); !sweep1 {
		t.Fatal("outage reconnect C1 must require sweep")
	}

	// While Sweep 1 is still running RPCs, the host reboots (boot1) and reconnects on C2.
	conn2 := conn1.Add(30 * time.Second)
	boot1 := conn1.Add(10 * time.Second).Unix()
	if _, rebooted, sweep2, _ := l.RecordConnect(ctx, "nas", conn2, conn2, boot1, 10*time.Minute, st.save, nil); !rebooted || !sweep2 {
		t.Fatalf("newer reboot reconnect C2 must require sweep: rebooted=%v sweep=%v", rebooted, sweep2)
	}

	// Stale Sweep 1 completes after C2 connected and calls MarkSwept(C1, boot0).
	// It must NOT clear sweepPending for C2 or advance lastOnline past the unfinished outage.
	l.MarkSwept(ctx, "nas", conn1, boot0, conn1, st.save, nil)

	// A retry of C2 (or NoteOnline heartbeat before C2's sweep completes) must still see C2 as unswept.
	if flush := l.NoteOnline("nas", conn2.Add(2*time.Minute)); flush != nil {
		flush(ctx, st.save, nil)
	}
	_, rebootedRetry, sweepRetry, prevRetry := l.RecordConnect(ctx, "nas", conn2.Add(3*time.Minute), conn2, boot1, 10*time.Minute, st.save, nil)
	if !rebootedRetry || !sweepRetry || !prevRetry.Equal(base) {
		t.Fatalf("stale MarkSwept cleared newer pending sweep C2: rebooted=%v sweep=%v prev=%v want true/true/%v",
			rebootedRetry, sweepRetry, prevRetry, base)
	}

	// Now Sweep 2 finishes cleanly and marks C2/boot1 swept.
	l.MarkSwept(ctx, "nas", conn2, boot1, conn2.Add(3*time.Minute), st.save, nil)

	// Another late MarkSwept from Sweep 1 arriving AFTER Sweep 2 finished must NOT regress bootTime
	// or sweptConnAt back to (C1, boot0).
	l.MarkSwept(ctx, "nas", conn1, boot0, conn1, st.save, nil)

	// A brief reconnect on the same boot1 must NOT falsely detect a reboot due to regressed bootTime.
	conn3 := conn2.Add(5 * time.Minute)
	_, falseReboot, falseSweep, _ := l.RecordConnect(ctx, "nas", conn3, conn3, boot1, 10*time.Minute, st.save, nil)
	if falseReboot || falseSweep {
		t.Fatalf("late stale MarkSwept regressed bootTime and caused spurious sweep: rebooted=%v sweep=%v",
			falseReboot, falseSweep)
	}
}

func TestLedgerPendingRebootSweepSurvivesReconnectBeforeBootTimePopulated(t *testing.T) {
	ctx := context.Background()
	st := newMemSettingStore()
	base := time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC)
	boot0 := base.Add(-time.Hour).Unix()

	var l Ledger
	l.Hydrate(ctx, func(s string) string { return s }, st.load, nil)
	l.RecordConnect(ctx, "nas", base, base, boot0, 10*time.Minute, st.save, nil)

	// Fast reboot: outage is only 2m (< 10m), so rebooted is the sole reason shouldSweep is true.
	conn1 := base.Add(2 * time.Minute)
	boot1 := base.Add(time.Minute).Unix()
	_, rebooted, sweep, _ := l.RecordConnect(ctx, "nas", conn1, conn1, boot1, 10*time.Minute, st.save, nil)
	if !rebooted || !sweep {
		t.Fatalf("fast reboot must require sweep: rebooted=%v sweep=%v", rebooted, sweep)
	}

	// Before Sweep 1 completes, a reconnect arrives whose MachineResources has not populated BootTime yet (0).
	conn2 := conn1.Add(15 * time.Second)
	_, rebooted2, sweep2, _ := l.RecordConnect(ctx, "nas", conn2, conn2, 0, 10*time.Minute, st.save, nil)
	if !rebooted2 || !sweep2 {
		t.Fatalf("reconnect with bootTime=0 must not drop pending reboot sweep: rebooted=%v sweep=%v", rebooted2, sweep2)
	}

	// Once the newer sweep finishes with boot1, subsequent short reconnects with boot1 stay clean.
	l.MarkSwept(ctx, "nas", conn2, boot1, conn2, st.save, nil)
	conn3 := conn2.Add(time.Minute)
	if _, r3, s3, _ := l.RecordConnect(ctx, "nas", conn3, conn3, boot1, 10*time.Minute, st.save, nil); r3 || s3 {
		t.Fatalf("settled reboot must not re-sweep: rebooted=%v sweep=%v", r3, s3)
	}
}

func TestLedgerMarkSweptMonotonicityProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		st := newMemSettingStore()
		base := time.Date(2026, 12, 13, 7, 0, 0, 0, time.UTC)
		boot0 := base.Add(-time.Hour).Unix()

		var l Ledger
		l.RecordConnect(ctx, "nas", base, base, boot0, 10*time.Minute, st.save, nil)

		type pendingSweep struct {
			conn time.Time
			boot int64
			now  time.Time
		}
		var inFlight []pendingSweep
		curNow := base
		curBoot := boot0
		maxSweptConn := time.Time{}
		maxSweptBoot := boot0

		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 2).Draw(rt, "op")
			switch op {
			case 0: // Reconnect (possibly after outage and/or reboot)
				deltaSec := rapid.IntRange(5, 900).Draw(rt, "deltaSec")
				curNow = curNow.Add(time.Duration(deltaSec) * time.Second)
				didReboot := rapid.Bool().Draw(rt, "reboot")
				if didReboot {
					curBoot = curNow.Add(-2 * time.Second).Unix()
				}
				reportBoot := curBoot
				if rapid.IntRange(0, 4).Draw(rt, "omitBoot") == 0 {
					reportBoot = 0
				}
				_, _, shouldSweep, _ := l.RecordConnect(ctx, "nas", curNow, curNow, reportBoot, 10*time.Minute, st.save, nil)
				if shouldSweep {
					inFlight = append(inFlight, pendingSweep{conn: curNow, boot: reportBoot, now: curNow})
				}
			case 1: // Complete an arbitrary in-flight sweep (possibly out-of-order stale)
				if len(inFlight) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(inFlight)-1).Draw(rt, "sweepIdx")
				sw := inFlight[idx]
				inFlight = append(inFlight[:idx], inFlight[idx+1:]...)

				l.MarkSwept(ctx, "nas", sw.conn, sw.boot, sw.now, st.save, nil)

				l.mu.Lock()
				rec := l.records[0]
				l.mu.Unlock()
				if rec.bootTime < maxSweptBoot {
					rt.Fatalf("bootTime regressed: got %d < prior max %d", rec.bootTime, maxSweptBoot)
				}
				if !maxSweptConn.IsZero() && !rec.sweptConnAt.IsZero() && rec.sweptConnAt.Before(maxSweptConn) {
					rt.Fatalf("sweptConnAt regressed: got %v < prior max %v", rec.sweptConnAt, maxSweptConn)
				}
				if rec.bootTime > maxSweptBoot {
					maxSweptBoot = rec.bootTime
				}
				if rec.sweptConnAt.After(maxSweptConn) {
					maxSweptConn = rec.sweptConnAt
				}
			case 2: // NoteOnline heartbeat
				curNow = curNow.Add(30 * time.Second)
				l.NoteOnline("nas", curNow)
			}
		}
	})
}
