package record

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCanDetachReclaimedHerdrPane(t *testing.T) {
	hostBoot := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	nodeBoot := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	runAt := nodeBoot

	cases := []struct {
		name      string
		startedAt time.Time
		ranAt     int64
		paneRun   *time.Time
		cause     proto.StopCause
		stopAt    int64
		nodeBoot  time.Time
		boundary  time.Time
		want      bool
	}{
		{
			name:      "started after nodeBoot with StopUnknown",
			startedAt: nodeBoot.Add(time.Minute),
			cause:     proto.StopUnknown,
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      true,
		},
		{
			name:      "resumed in this node run with paneRun and StopIdle",
			startedAt: hostBoot.Add(-time.Hour),
			paneRun:   &runAt,
			cause:     proto.StopIdle,
			stopAt:    nodeBoot.Add(5 * time.Minute).UnixNano(),
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      true,
		},
		{
			name:      "resumed pre-boot conversation with RanAt in current host epoch across personad hot restart",
			startedAt: hostBoot.Add(-24 * time.Hour),
			ranAt:     nodeBoot.Add(-10 * time.Minute).Unix(),
			cause:     proto.StopUnknown,
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      true,
		},
		{
			name:      "cross personad hot restart with StopUnknown on same herdr/host epoch",
			startedAt: hostBoot.Add(2 * time.Hour),
			cause:     proto.StopUnknown,
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      true,
		},
		{
			name:      "cross personad hot restart with StopIdle before nodeBoot on same host epoch",
			startedAt: hostBoot.Add(2 * time.Hour),
			cause:     proto.StopIdle,
			stopAt:    nodeBoot.Add(-5 * time.Minute).UnixNano(),
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      true,
		},
		{
			name:      "cross personad hot restart with StopTaskCompleted on same host epoch",
			startedAt: hostBoot.Add(2 * time.Hour),
			cause:     proto.StopTaskCompleted,
			stopAt:    nodeBoot.Add(-5 * time.Minute).UnixNano(),
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      true,
		},
		{
			name:      "stale StopRestart from hot restart on same host epoch can detach closed pane",
			startedAt: hostBoot.Add(2 * time.Hour),
			cause:     proto.StopRestart,
			stopAt:    nodeBoot.Add(-time.Minute).UnixNano(),
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      true,
		},
		{
			name:      "pre-reboot session without paneRun or current-epoch RanAt is not detached",
			startedAt: hostBoot.Add(-time.Hour),
			ranAt:     hostBoot.Add(-2 * time.Minute).Unix(),
			cause:     proto.StopUnknown,
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      false,
		},
		{
			name:      "pre-reboot StopRestart is not detached by finished_close",
			startedAt: hostBoot.Add(-time.Hour),
			ranAt:     hostBoot.Add(-2 * time.Minute).Unix(),
			paneRun:   &runAt,
			cause:     proto.StopRestart,
			stopAt:    nodeBoot.Add(time.Minute).UnixNano(),
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      false,
		},
		{
			name:      "StopIdle with missing revision is not detached",
			startedAt: hostBoot.Add(2 * time.Hour),
			cause:     proto.StopIdle,
			stopAt:    0,
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      false,
		},
		{
			name:      "StopIdle before host boot is not detached",
			startedAt: hostBoot.Add(2 * time.Hour),
			cause:     proto.StopIdle,
			stopAt:    hostBoot.Add(-time.Minute).UnixNano(),
			nodeBoot:  nodeBoot,
			boundary:  hostBoot,
			want:      false,
		},
		{
			name:      "zero nodeBoot fails closed",
			startedAt: nodeBoot.Add(time.Minute),
			cause:     proto.StopUnknown,
			nodeBoot:  time.Time{},
			boundary:  hostBoot,
			want:      false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := canDetachReclaimedHerdrPane(tc.startedAt, tc.ranAt, tc.paneRun, tc.cause, tc.stopAt, tc.nodeBoot, tc.boundary); got != tc.want {
				t.Fatalf("canDetachReclaimedHerdrPane = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRestartBoundary(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	hostBoot := t0
	hostStart := t0.Add(2 * time.Hour)
	nodeBoot := t0.Add(10 * time.Hour)

	if got := RestartBoundary(nodeBoot, hostBoot, hostStart); !got.Equal(hostStart) {
		t.Fatalf("both hostBoot and hostStart: got %v, want %v", got, hostStart)
	}
	if got := RestartBoundary(nodeBoot, hostStart, hostBoot); !got.Equal(hostStart) {
		t.Fatalf("hostBoot later than hostStart: got %v, want %v", got, hostStart)
	}
	if got := RestartBoundary(nodeBoot, hostBoot, time.Time{}); !got.Equal(hostBoot) {
		t.Fatalf("hostBoot only: got %v, want %v", got, hostBoot)
	}
	if got := RestartBoundary(nodeBoot, time.Time{}, hostStart); !got.Equal(hostStart) {
		t.Fatalf("hostStart only: got %v, want %v", got, hostStart)
	}
	if got := RestartBoundary(nodeBoot, time.Time{}, time.Time{}); !got.Equal(nodeBoot) {
		t.Fatalf("fallback to nodeBoot: got %v, want %v", got, nodeBoot)
	}
}

func TestClassifyRestartInterruption(t *testing.T) {
	const win = 10 * time.Minute
	boundary := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	before := boundary.Add(-2 * time.Hour)
	after := boundary.Add(30 * time.Minute)

	cases := []struct {
		name      string
		startedAt time.Time
		ranAt     int64
		cause     proto.StopCause
		stopAt    int64
		nodeBoot  time.Time
		hostBoot  time.Time
		hostStart time.Time
		wantInt   bool
		wantRec   bool
	}{
		{
			name:      "ran until restart records restart",
			startedAt: before,
			ranAt:     boundary.Add(-2 * time.Minute).Unix(),
			cause:     proto.StopUnknown,
			hostBoot:  boundary,
			wantInt:   true,
			wantRec:   true,
		},
		{
			name:      "os reboot stays interrupted even when herdr starts 30m later",
			startedAt: before,
			ranAt:     boundary.Add(-2 * time.Minute).Unix(),
			cause:     proto.StopUnknown,
			nodeBoot:  boundary.Add(15 * time.Second),
			hostBoot:  boundary,
			hostStart: boundary.Add(30 * time.Minute),
			wantInt:   true,
			wantRec:   true,
		},
		{
			name:      "herdr restart cuts off session even when os booted days ago",
			startedAt: before,
			ranAt:     boundary.Add(-2 * time.Minute).Unix(),
			cause:     proto.StopUnknown,
			nodeBoot:  boundary.Add(time.Minute),
			hostBoot:  boundary.Add(-72 * time.Hour),
			hostStart: boundary,
			wantInt:   true,
			wantRec:   true,
		},
		{
			name:      "personad hot restart does not mark session interrupted",
			startedAt: boundary.Add(2 * time.Hour),
			ranAt:     boundary.Add(3*time.Hour - 2*time.Minute).Unix(),
			cause:     proto.StopUnknown,
			nodeBoot:  boundary.Add(3 * time.Hour),
			hostBoot:  boundary,
			hostStart: boundary.Add(time.Minute),
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "ran long before restart stays offline",
			startedAt: before,
			ranAt:     boundary.Add(-3 * time.Hour).Unix(),
			cause:     proto.StopUnknown,
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "legacy unknown without RanAt still marks interrupted",
			startedAt: before,
			ranAt:     0,
			cause:     proto.StopUnknown,
			nodeBoot:  boundary,
			wantInt:   true,
			wantRec:   false,
		},
		{
			name:      "started after boundary stays offline",
			startedAt: after,
			ranAt:     after.Add(5 * time.Minute).Unix(),
			cause:     proto.StopUnknown,
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "StopIdle exempt",
			startedAt: before,
			ranAt:     boundary.Add(-time.Minute).Unix(),
			cause:     proto.StopIdle,
			stopAt:    boundary.Add(-30 * time.Second).UnixNano(),
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "StopUser exempt",
			startedAt: before,
			ranAt:     boundary.Add(-time.Minute).Unix(),
			cause:     proto.StopUser,
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "StopTimeout exempt",
			startedAt: before,
			ranAt:     boundary.Add(-time.Minute).Unix(),
			cause:     proto.StopTimeout,
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "StopTaskCompleted exempt",
			startedAt: before,
			ranAt:     boundary.Add(-time.Minute).Unix(),
			cause:     proto.StopTaskCompleted,
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "StopExit exempt",
			startedAt: before,
			ranAt:     boundary.Add(-time.Minute).Unix(),
			cause:     proto.StopExit,
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "real StopRestart within window stays interrupted",
			startedAt: before,
			ranAt:     boundary.Add(-3 * time.Minute).Unix(),
			cause:     proto.StopRestart,
			hostBoot:  boundary,
			wantInt:   true,
			wantRec:   false,
		},
		{
			name:      "real StopRestart without RanAt stays interrupted",
			startedAt: before,
			ranAt:     0,
			cause:     proto.StopRestart,
			hostBoot:  boundary,
			wantInt:   true,
			wantRec:   false,
		},
		{
			name:      "stale historical StopRestart from earlier hot restart heals to offline",
			startedAt: before,
			ranAt:     boundary.Add(-2 * time.Hour).Unix(),
			cause:     proto.StopRestart,
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "historical StopRestart started after real host boot heals to offline",
			startedAt: after,
			ranAt:     after.Add(10 * time.Minute).Unix(),
			cause:     proto.StopRestart,
			nodeBoot:  after.Add(12 * time.Minute),
			hostBoot:  boundary,
			hostStart: boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "historical StopRestart with stopCauseAt before boundary heals to offline",
			startedAt: before,
			ranAt:     0,
			cause:     proto.StopRestart,
			stopAt:    boundary.Add(-time.Hour).UnixNano(),
			hostBoot:  boundary,
			wantInt:   false,
			wantRec:   false,
		},
		{
			name:      "future unknown cause keeps interrupted",
			startedAt: before,
			ranAt:     0,
			cause:     proto.StopCause("future"),
			nodeBoot:  boundary,
			wantInt:   true,
			wantRec:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotInt, gotRec, _ := ClassifyRestartInterruption(tc.startedAt, tc.ranAt, tc.cause, tc.stopAt, tc.nodeBoot, tc.hostBoot, tc.hostStart, win)
			if gotInt != tc.wantInt || gotRec != tc.wantRec {
				t.Fatalf("got interrupted=%v record=%v, want interrupted=%v record=%v", gotInt, gotRec, tc.wantInt, tc.wantRec)
			}
		})
	}
}
