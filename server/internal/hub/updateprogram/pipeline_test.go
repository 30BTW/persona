package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// installing is one Install on a disposable hub. steps are what it asked the updater for, in order. The fields below
// answer it: a test changes them from a hook, as the user, the clients and the computers would.
type installing struct {
	*switching
	deps     InstallDeps
	auto     bool
	approval *Approval
	hooks    map[string]func(n int) error // by step, with how often it came
	steps    []string
	counts   map[string]int

	busy        []BusyItem
	now, autoOn bool
	found       PreflightResult
	risk        proto.HubUpgradeRisk
	current     *Approval
	cancel      context.CancelFunc

	shown    [][]BusyItem
	record   HistoryRecord
	failure  error
	retained bool
}

func newInstalling(t *testing.T, source string) *installing {
	t.Helper()
	s := &installing{switching: newSwitching(t, source), hooks: map[string]func(int) error{}, counts: map[string]int{}, autoOn: true}
	s.withEdge(t, nil)
	handover := s.switching.deps.Handover
	s.switching.deps.Handover = func(ctx context.Context, run string, build int64) (error, error) {
		if ctx.Err() != nil {
			t.Error("a cancel reached the handover")
		}
		if err := s.step("hand over"); err != nil {
			return err, err
		}
		return handover(ctx, run, build)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	s.cancel = cancel
	claim := s.switching.deps.Claim
	s.switching.deps.Claim = func() error { defer cancel(); return claim() } // the user's time to cancel is over
	target := s.staging.deps.Target
	s.staging.deps.Target = func() (string, error) {
		if err := s.step("target"); err != nil {
			return "", err
		}
		return target()
	}
	s.deps = InstallDeps{
		Prepare: s.staging.deps, Version: "1.0.0", Lang: func() i18n.Lang { return i18n.En }, IdleEvery: time.Millisecond, MaxWait: time.Minute,
		Switch: func(started time.Time, auto bool) SwitchDeps {
			d := s.switching.deps
			d.From.Started, d.From.Auto = started, auto
			return d
		},
		Cancellable: func(context.Context) context.Context { return ctx },
		Built: func(r *update.Published) {
			if r.Source == "" {
				t.Error("offered before its files were made")
			}
			_ = s.step("built")
		},
		Judge: func(_ context.Context, _ *update.Published, _ PreflightResult, approval *Approval, auto bool) (proto.HubUpgradeRisk, bool) {
			if approval.Allows(s.risk, s.current, auto) {
				return s.risk, false
			}
			return s.risk, s.step("ask") == nil
		},
		ShowBusy: func(shown []BusyItem) (bool, bool) { s.shown = append(s.shown, shown); return s.now, s.autoOn },
		AutoOn:   func() bool { return s.autoOn },
		Status:   func(state string) { _ = s.step(state) },
		Failed: func(_ context.Context, _ *update.Published, record HistoryRecord, err error, retained bool) {
			s.record, s.failure, s.retained = record, err, retained
			_ = s.step("failed")
		},
		Admit: func() error { return s.step("admit") },
		Check: func(_ context.Context, _ *update.Published, program string) PreflightResult {
			if _, err := os.Stat(program); err != nil {
				t.Error(err)
			}
			_ = s.step("check")
			return s.found
		},
		Busy: func() []BusyItem { _ = s.step("busy"); return s.busy },
		RefusalBusy: func(refusal error, _ []BusyItem) []BusyItem {
			return []BusyItem{{MachineID: "box", Machine: "Box", Title: refusal.Error()}}
		},
		CheckIdle: func() error { return s.step("idle") },
		Backup: func(ctx context.Context, _ *update.Published, target string) (*update.DevelopmentBackup, error) {
			if target != s.target {
				t.Errorf("snapshot of %s", target)
			}
			if err := s.step("snapshot"); err != nil {
				return nil, err
			}
			if ctx.Err() != nil {
				t.Error("a cancel reached the snapshot")
			}
			return &update.DevelopmentBackup{ID: "snapshot-now"}, nil
		},
	}
	return s
}

func (s *installing) step(name string) error {
	s.steps = append(s.steps, name)
	s.counts[name]++
	if hook := s.hooks[name]; hook != nil {
		return hook(s.counts[name])
	}
	return nil
}

func (s *installing) install(t *testing.T, want ...string) {
	t.Helper()
	Install(t.Context(), s.deps, s.release, s.auto, s.approval)
	if !slices.Equal(s.steps, want) {
		t.Errorf("did\n  %q\nwant\n  %q", s.steps, want)
	}
}

func (s *installing) requireFailed(t *testing.T, want error, retained bool) {
	t.Helper()
	if s.counts["failed"] != 1 || s.failure == nil || i18n.Localize(s.failure, i18n.En) != i18n.Localize(want, i18n.En) || s.retained != retained {
		t.Errorf("failed %d times, retained %t: %v; want %v", s.counts["failed"], s.retained, s.failure, want)
	}
}

var conversation = []BusyItem{{MachineID: "box", Machine: "Box", SessionID: "s1", Title: "Working turn"}}

// The way of every kind of release, and what a wait adds to it. What was made here is checked before it waits, and the
// data is saved only once the hub is idle.
func TestInstallGoesFromTheFilesToTheHandover(t *testing.T) {
	for _, tc := range []struct {
		source string
		waits  bool
		edit   func(*testing.T, *installing)
		want   string
	}{
		{source: "stable", want: "busy target admit check admit idle"},
		{source: "beta", waits: true, want: "busy waiting_idle busy target admit check admit idle"},
		{source: "development", want: "built busy target admit check snapshot check admit idle"},
		{source: "saved", waits: true, want: "built busy check waiting_idle busy target admit check snapshot check admit idle"},
		{source: "stable", want: "busy target admit check idle", edit: func(_ *testing.T, s *installing) { s.release.Manifest.MinClientProtocol = 0 }},
	} {
		t.Run(fmt.Sprintf("%s, waits %t", tc.source, tc.waits), func(t *testing.T) {
			s := newInstalling(t, tc.source)
			if tc.edit != nil {
				tc.edit(t, s)
			}
			if tc.waits {
				s.busy = conversation
				s.hooks["waiting_idle"] = func(int) error { s.busy = nil; return nil }
			}
			s.install(t, append(strings.Fields(tc.want), "hand over")...)
			var p update.Pending
			_, err := update.Load(update.PendingPath(s.deps.Prepare.Dir), &p)
			check(t, err)
			if (p.Backup != nil) != strings.Contains(tc.want, "snapshot") {
				t.Errorf("the recovery record has snapshot %v", p.Backup)
			}
		})
	}
}

// A controlled switch makes its own backup, so there is no snapshot.
func TestInstallTakesNoSnapshotBeforeAControlledSwitch(t *testing.T) {
	s := newInstalling(t, "development")
	s.found = PreflightResult{}.WithPlan(seedCutoverPlan(t))
	s.install(t, "built", "busy", "target", "admit", "check", "admit", "idle")
	if last := s.did[len(s.did)-1]; !strings.HasPrefix(last, "switch controlled: ") {
		t.Errorf("did %q", s.did)
	}
}

// Every reason to stop waiting, each with nothing installed.
func TestInstallStopsWaiting(t *testing.T) {
	for name, tc := range map[string]struct {
		auto     bool
		onWait   func(*installing)
		edit     func(*installing)
		want     error
		handOver bool
	}{
		"cancelled":                           {onWait: func(s *installing) { s.cancel() }, want: context.Canceled},
		"too long for a conversation":         {edit: func(s *installing) { s.deps.MaxWait = 0 }, want: ErrUpdateBusy},
		"automatic updates went off":          {auto: true, onWait: func(s *installing) { s.autoOn = false }, want: errAutoOff},
		"they were off for a manual one":      {edit: func(s *installing) { s.autoOn = false }, onWait: func(s *installing) { s.busy = nil }, handOver: true},
		"the user does not want to wait":      {onWait: func(s *installing) { s.now = true }, handOver: true},
		"the user never wanted to wait":       {edit: func(s *installing) { s.now = true; s.deps.MaxWait = 0 }, handOver: true},
		"cancelled before the first look":     {edit: func(s *installing) { s.hooks["busy"] = func(int) error { s.cancel(); return nil } }, want: context.Canceled},
		"automatic updates were off all time": {auto: true, edit: func(s *installing) { s.autoOn = false }, want: errAutoOff},
	} {
		t.Run(name, func(t *testing.T) {
			s := newInstalling(t, "stable")
			s.auto, s.busy = tc.auto, conversation
			s.hooks["waiting_idle"] = func(int) error {
				if tc.onWait != nil {
					tc.onWait(s)
				}
				return nil
			}
			if tc.edit != nil {
				tc.edit(s)
			}
			Install(t.Context(), s.deps, s.release, s.auto, nil)
			if handed := s.counts["hand over"] == 1; handed != tc.handOver {
				t.Fatalf("handed over %t: %q, %v", handed, s.steps, s.failure)
			}
			if !tc.handOver {
				s.requireFailed(t, tc.want, false)
			}
		})
	}
}

// A computer that is busy at the last look, or at the handover, sends the update back to waiting. The status names it
// until every computer is idle; the check is made again, the snapshot is not.
func TestInstallWaitsAgainForALateRefusal(t *testing.T) {
	for _, at := range []string{"idle", "hand over"} {
		t.Run(at, func(t *testing.T) {
			s := newInstalling(t, "development")
			refusal := IdleRefusal("box", "session_busy_or_unknown")
			s.hooks[at] = func(n int) error {
				if n > 2 {
					return nil
				}
				if at == "hand over" {
					s.cancel() // too late: the switch has claimed the update
				}
				return refusal
			}
			round := []string{"waiting_idle", "busy", "target", "admit", "check", "admit", "idle"}
			first := []string{"built", "busy", "target", "admit", "check", "snapshot", "check", "admit", "idle"}
			if at == "hand over" {
				first, round = append(first, at), append(round, at)
			}
			want := slices.Concat(first, []string{"busy"}, round, []string{"busy"}, round)
			if at == "idle" {
				want = append(want, "hand over")
			}
			s.install(t, want...)
			named := 0
			for _, shown := range s.shown {
				if len(shown) == 1 && shown[0].Title == refusal.Error() {
					named++
				}
			}
			if last := s.shown[len(s.shown)-1]; named != 4 || last != nil {
				t.Errorf("the status named the computer %d times and ended with %v", named, last)
			}
		})
	}
}

func TestInstallCancelledAfterARefusalDoesNotLookAgain(t *testing.T) {
	s := newInstalling(t, "development")
	s.hooks["idle"] = func(int) error { s.cancel(); return hubedge.ErrBusy }
	s.install(t, "built", "busy", "target", "admit", "check", "snapshot", "check", "admit", "idle", "failed")
	s.requireFailed(t, context.Canceled, false)
}

// Time spent on tries counts: a hub that is always busy at the last moment does not keep the update waiting forever.
func TestInstallGivesUpOnRefusals(t *testing.T) {
	s := newInstalling(t, "stable")
	s.deps.MaxWait = 0
	s.hooks["idle"] = func(int) error { return errors.New("fixture refusal") }
	s.install(t, "busy", "target", "admit", "check", "admit", "idle", "busy", "failed")
	s.requireFailed(t, i18n.Err("hub-selfupdate.err_waited_computer", i18n.Args{"computer": i18n.Verbatim("Box"), "reason": "fixture refusal"}), false)
}

// The switch follows the last check, not an earlier one.
func TestInstallPlansFromTheLastCheck(t *testing.T) {
	s := newInstalling(t, "stable")
	s.found = PreflightResult{}.WithPlan(seedCutoverPlan(t))
	s.hooks["idle"] = func(n int) error {
		if n == 1 {
			s.found = PreflightResult{}
			return hubedge.ErrBusy
		}
		return nil
	}
	Install(t.Context(), s.deps, s.release, false, nil)
	if s.counts["hand over"] != 1 || slices.ContainsFunc(s.did, func(d string) bool { return strings.Contains(d, "controlled") }) {
		t.Errorf("did %q, then %q", s.steps, s.did)
	}
}

// A warning stops the update with a question, whenever it is found, unless the owner answered this very warning.
func TestInstallAsksTheOwner(t *testing.T) {
	warning := proto.HubUpgradeRiskClientCompatWarning
	ask := func() *Approval { return NewApproval(offered("a"), clients("tablet")) }
	for _, tc := range []struct {
		name, source string
		auto         bool
		edit         func(*installing)
		checks       int
		handOver     bool
	}{
		{name: "not answered", source: "stable", checks: 1},
		{name: "answered", source: "stable", edit: func(s *installing) { s.approval = s.current }, checks: 1, handOver: true},
		{name: "answered, but automatic", source: "stable", auto: true, edit: func(s *installing) { s.approval = s.current }, checks: 1},
		{name: "another warning was answered", source: "stable", edit: func(s *installing) { s.approval = ask() }, checks: 1},
		{name: "before it waits", source: "development", edit: func(s *installing) { s.busy = conversation }, checks: 1},
		{name: "it returned after a refusal", source: "stable", edit: func(s *installing) {
			s.approval = s.current
			s.hooks["idle"] = func(int) error { s.current = ask(); return hubedge.ErrBusy }
		}, checks: 2},
		{name: "it changed with the snapshot", source: "saved", edit: func(s *installing) {
			s.approval = s.current
			s.hooks["snapshot"] = func(int) error { s.current = ask(); return nil }
		}, checks: 2},
		{name: "it went away with the snapshot", source: "saved", edit: func(s *installing) {
			s.approval = s.current
			s.hooks["snapshot"] = func(int) error { s.current, s.risk = nil, ""; return nil }
		}, checks: 2, handOver: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newInstalling(t, tc.source)
			s.auto, s.risk, s.current = tc.auto, warning, ask()
			if tc.edit != nil {
				tc.edit(s)
			}
			Install(t.Context(), s.deps, s.release, s.auto, s.approval)
			if s.counts["check"] != tc.checks || (s.counts["hand over"] == 1) != tc.handOver || (s.counts["ask"] == 1) == tc.handOver || s.counts["failed"] != 0 {
				t.Errorf("did %q", s.steps)
			}
			if !tc.handOver && len(s.did) != 0 {
				t.Errorf("a question came with %q", s.did)
			}
		})
	}
}

// Whatever fails ends the update once, says why, and leaves nothing behind.
func TestInstallFailsFromEveryStep(t *testing.T) {
	boom := errors.New("fixture failure")
	at := func(step string, n int) func(*installing) {
		return func(s *installing) {
			s.hooks[step] = func(i int) error {
				if i == n {
					return boom
				}
				return nil
			}
		}
	}
	blocked := func(found PreflightResult) func(*installing) {
		return func(s *installing) { s.risk, s.found = proto.HubUpgradeRiskHardBlock, found }
	}
	bridge := "1.5.0"
	for _, tc := range []struct {
		name, source string
		auto         bool
		edit         func(*installing)
		want         error
		backup       bool
	}{
		{name: "files", source: "development", auto: true, edit: func(s *installing) {
			s.deps.Prepare.Hold = func(*update.Manifest) string { return boom.Error() }
		}, want: boom},
		{name: "installed program", source: "stable", edit: at("target", 1), want: boom},
		{name: "a service moved during the wait", source: "stable", edit: func(s *installing) {
			s.deps.Prepare.Unreplaced = func(*update.Published) error {
				if s.counts["busy"] > 0 {
					return boom
				}
				return nil
			}
		}, want: boom},
		{name: "another installation before the check", source: "stable", edit: at("admit", 1), want: boom},
		{name: "another installation after the check", source: "saved", edit: at("admit", 2), want: boom, backup: true},
		{name: "snapshot", source: "saved", edit: at("snapshot", 1), want: boom},
		{name: "automatic updates went off before the snapshot", source: "development", auto: true, edit: func(s *installing) {
			s.hooks["admit"] = func(int) error { s.autoOn = false; return nil }
		}, want: errAutoOff},
		{name: "cancelled while it was checked", source: "development", edit: func(s *installing) {
			s.hooks["check"] = func(int) error { s.cancel(); return nil }
			s.risk = proto.HubUpgradeRiskHardBlock
		}, want: context.Canceled},
		{name: "cancelled during the snapshot", source: "development", edit: func(s *installing) {
			s.hooks["snapshot"] = func(int) error { s.cancel(); return nil }
		}, want: context.Canceled, backup: true},
		{name: "blocked", source: "stable", edit: blocked(PreflightResult{}), want: ErrUpgradePreflight},
		{name: "blocked by its own check", source: "stable", edit: blocked(PreflightResult{problem: "err_no_binary"}), want: i18n.Err("hub-selfupdate.err_no_binary")},
		{name: "blocked until another version", source: "stable", edit: blocked(PreflightResult{problem: "upgrade_checks_blocked", bridge: &bridge}), want: installupgrade.BridgeMessage(bridge)},
		{name: "switch", source: "saved", edit: at("hand over", 1), want: i18n.Err("hub-selfupdate.err_no_start", i18n.Args{"error": boom.Error()}), backup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newInstalling(t, tc.source)
			s.auto = tc.auto
			tc.edit(s)
			Install(t.Context(), s.deps, s.release, s.auto, nil)
			s.requireFailed(t, tc.want, false)
			r := s.record
			if r.FromVersion != "1.0.0" || r.ToVersion != s.release.Manifest.Version || r.ToBuild != 2 || r.Result != "failed" || r.Auto != tc.auto || r.Commit != stagedCommit ||
				r.Reason != i18n.Localize(tc.want, i18n.En) || r.Started.IsZero() || r.Ended.Before(r.Started) || (r.Source == "web-dev") != (tc.source != "stable") || (r.Backup != nil) != tc.backup {
				t.Errorf("recorded %+v", r)
			}
			if got := s.onDisk(t); got != untouched {
				t.Errorf("left %q", got)
			}
			for _, path := range []string{StagedDir(s.deps.Prepare.Dir, 2), s.made} { // the downloads and the build
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("%s stayed: %v", path, err)
				}
			}
			if last := s.steps[len(s.steps)-1]; last != "failed" {
				t.Errorf("%q came after the failure", last)
			}
		})
	}
}

// Files that recovery may need outlive the failure. The reason says so, unless it is about recovery already.
func TestInstallKeepsWhatRecoveryNeeds(t *testing.T) {
	recovery := i18n.T(i18n.En, "hub-selfupdate.err_development_recovery")
	for name, tc := range map[string]struct {
		edit    func(*testing.T, *installing)
		reason  string
		touched bool
	}{
		"an earlier update": {edit: func(t *testing.T, s *installing) {
			check(t, update.Save(update.PendingPath(s.deps.Prepare.Dir), update.Pending{FromBuild: 7}))
		}, reason: i18n.Localize(ErrUpgradeRecovery, i18n.En)},
		"an earlier update, found by the switch": {edit: func(t *testing.T, s *installing) {
			s.hooks["idle"] = func(int) error {
				return update.Save(update.PendingPath(s.deps.Prepare.Dir), update.Pending{FromBuild: 7})
			}
		}, reason: i18n.Localize(ErrUpgradeRecovery, i18n.En), touched: true},
		"a development attempt": {edit: func(t *testing.T, s *installing) {
			s.hooks["admit"] = func(int) error {
				return errors.Join(update.Save(update.DevelopmentAdoptionPath(s.deps.Prepare.Dir), update.Pending{}), errors.New("fixture failure"))
			}
		}, reason: "fixture failure; " + recovery, touched: true},
		"this one could not go back": {edit: func(t *testing.T, s *installing) {
			s.switching.deps.Handover = nil
			s.switching.deps.Rollback.Exec = func(string) error { return errors.Join(os.Remove(s.target+".prev"), errors.New("fixture failure")) }
		}, reason: "fixture failure; " + recovery, touched: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newInstalling(t, "stable")
			staged := StagedDir(s.deps.Prepare.Dir, 2)
			check(t, os.MkdirAll(staged, 0o700))
			tc.edit(t, s)
			Install(t.Context(), s.deps, s.release, false, nil)
			if s.counts["failed"] != 1 || !s.retained || s.record.Reason != tc.reason || tc.touched != (s.counts["busy"] > 0) {
				t.Errorf("failed %d times, retained %t, %q after %q", s.counts["failed"], s.retained, s.record.Reason, s.steps)
			}
			if _, err := os.Stat(staged); err != nil {
				t.Error(err)
			}
		})
	}
}

// macOS signs the programs once, however often the update tries, and only those that were published.
func TestInstallSignsAPublishedReleaseOnce(t *testing.T) {
	for source, want := range map[string]int{"stable": 1, "development": 0} {
		s := newInstalling(t, source)
		asked := 0
		stubMacReleaseHooks(t)
		macReleaseSignHost = func() bool { asked++; return false }
		s.hooks["idle"] = func(n int) error {
			if n < 3 {
				return hubedge.ErrBusy
			}
			return nil
		}
		Install(t.Context(), s.deps, s.release, false, nil)
		if asked != want || s.counts["hand over"] != 1 {
			t.Errorf("%s: signed %d times in %q", source, asked, s.steps)
		}
	}
}
