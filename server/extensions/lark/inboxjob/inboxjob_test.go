package inboxjob_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/inboxjob"
	"github.com/nwverse/persona/server/extensions/lark/inboxjob/inboxjobtest"
	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	"github.com/nwverse/persona/server/extensions/lark/larkcli"
)

// The job over the host's records does what one collector over plain settings does. The built-in connector is compared
// with the job in internal/modules/lark/connector/larkcli, under the same name.
func TestInboxReadParityRapid(t *testing.T) {
	inboxjobtest.Parity(t, func(w *inboxjobtest.World, now func() time.Time, store inboxjobtest.Settings) inboxjobtest.Other {
		c := inboxread.New(larkcli.New(larkcli.Config{Bin: w.CLI, Profile: "example", Now: now}), now)
		c.SetInboxSource("cli", nil)
		c.SetStateStore(store)
		return c
	}, func(c inboxjobtest.Other) ([]wire.ConnectorInboxThing, error) {
		return c.(*inboxread.Collector).Collect(context.Background())
	}, func(things []wire.ConnectorInboxThing, err error) ([]wire.ConnectorInboxThing, error) {
		return things, err
	})
}

type world struct {
	*inboxjobtest.World
	*inboxjobtest.Host
	t *testing.T
}

func newWorld(t *testing.T) world {
	return world{inboxjobtest.NewWorld(t, t.TempDir()), inboxjobtest.NewHost(), t}
}

func (w world) start() *inboxjob.Job { return w.Start(func() time.Time { return w.Now }) }

func (w world) round(job *inboxjob.Job) {
	w.t.Helper()
	if err := job.Round(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

// threads are the threads the job hands over, oldest first.
func (w world) threads(job *inboxjob.Job) string {
	w.t.Helper()
	things, err := inboxjobtest.Collect(w.t.Context(), job)
	if err != nil {
		w.t.Fatal(err)
	}
	out := make([]string, len(things))
	for i, thing := range things {
		out[i] = strings.TrimPrefix(thing.Thread, "larkcli:chat:")
	}
	return strings.Join(out, " ")
}

// Without the host's config the extension runs no command, writes nothing and says nothing to the host. One that is
// taken away or cannot be read ends the collection at the next round.
func TestInboxNeedsTheHostsConfig(t *testing.T) {
	w := newWorld(t)
	w.Say(inboxjobtest.Direct, "ou_example_peer", "Direct question", "", false, 0)
	w.Publish()
	job := w.start()
	w.round(job)
	if calls := w.Calls(); len(calls) != 0 || w.Commits != 0 || w.Told != 0 || w.threads(job) != "" {
		t.Fatalf("an idle extension ran %q, committed %d times, told the host %d times", calls, w.Commits, w.Told)
	}
	w.Configure(w.Config())
	w.round(job)
	if got := w.threads(job); got != inboxjobtest.Direct || w.Told != 1 {
		t.Fatalf("collected %q, told the host %d times", got, w.Told)
	}
	w.Calls()
	commits := w.Commits
	w.Put(inboxjob.Collection, "config", []byte(`{"profile":1}`))
	if err := job.Round(t.Context()); err == nil {
		t.Fatal("a config that cannot be read passed")
	}
	if calls := w.Calls(); len(calls) != 0 || w.Commits != commits || w.threads(job) != "" || w.Told != 2 {
		t.Fatalf("kept collecting under old settings: %q, %d commits, told %d", calls, w.Commits-commits, w.Told)
	}
}

// inbox.collect answers from memory: it runs no command and reads no record, however old the last round is.
func TestInboxCollectMemoryOnly(t *testing.T) {
	w := newWorld(t)
	w.Configure(w.Config())
	job := w.start()
	w.round(job)
	w.Calls()
	w.Say(inboxjobtest.Direct, "ou_example_peer", "Direct question", "", false, 0)
	w.Publish()
	w.Now = w.Now.Add(time.Hour)
	records := w.Colls
	w.Colls = nil
	if got := w.threads(job); got != "" || len(w.Calls()) != 0 {
		t.Fatalf("collect read Lark: %q", got)
	}
	w.Colls = records
	w.round(job)
	if got := w.threads(job); got != inboxjobtest.Direct {
		t.Fatalf("the round's things = %q", got)
	}
}

// A chat that may not be read is never asked for: no history, no search over all chats. Settings that change during a
// round stop it before the next command.
func TestInboxVisibilityBeforeRead(t *testing.T) {
	for _, hide := range []func(*inboxjob.Config){
		func(c *inboxjob.Config) { c.ExcludeDirectChats = true },
		func(c *inboxjob.Config) { c.ExcludeChats = []string{inboxjobtest.Direct} },
		func(c *inboxjob.Config) { c.Options.InboxExcludeChats = []string{inboxjobtest.Direct} },
	} {
		w := newWorld(t)
		w.Say(inboxjobtest.Direct, "ou_example_peer", "Private", "", false, 0)
		w.Publish()
		cfg := w.Config()
		hide(&cfg)
		w.Configure(cfg)
		job := w.start()
		w.round(job)
		for _, call := range w.Calls() {
			if strings.Contains(call, "+messages-search") || strings.Contains(call, inboxjobtest.Direct) {
				t.Errorf("%+v: ran %s", cfg, call)
			}
		}
		if got := w.threads(job); got != "" || strings.Contains(string(w.Saved("things")), "Private") {
			t.Errorf("%+v: collected %q", cfg, got)
		}
	}

	w := newWorld(t)
	w.Say(inboxjobtest.Direct, "ou_example_peer", "Private", "", false, 0)
	w.Publish()
	w.Configure(w.Config())
	calls := 0
	host := &changing{Host: w.Host, on: func() {
		if calls++; calls == 3 { // the round's own look, who is signed in, then the first read
			cfg := w.Config()
			cfg.ExcludeDirectChats = true
			w.Configure(cfg)
		}
	}}
	job := inboxjob.New(func() time.Time { return w.Now })
	job.Use(host)
	w.round(job)
	if got := w.threads(job); got != "" || w.Commits != 0 {
		t.Fatalf("a round under old settings handed over %q in %d commits", got, w.Commits)
	}
	for _, call := range w.Calls() {
		if strings.HasPrefix(call, "im ") {
			t.Errorf("read under old settings: %s", call)
		}
	}
}

// Once settings changed or went away in the middle of a round, what was collected under the old ones is not handed over
// again: not in that round, nor until the next. That holds as well when the read that noticed swallowed the error, or
// when only the commit was refused.
func TestInboxRetiredSettingsWithdrawTheirThings(t *testing.T) {
	for _, gone := range []bool{false, true} {
		noticed := 0
		for look := 1; ; look++ {
			w := newWorld(t)
			w.Configure(w.Config())
			w.Say(inboxjobtest.Direct, "ou_example_peer", "Private", "", false, 0)
			w.Comment("ou_example_peer", false)
			w.Publish()
			armed, looks, seen := false, 0, ""
			var job *inboxjob.Job
			host := &changing{Host: w.Host, on: func() {
				if !armed {
					return
				}
				if looks++; looks == look+1 {
					seen = w.threads(job)
				}
				if looks != look {
					return
				}
				if gone {
					delete(w.Colls[inboxjob.Collection], "config")
					return
				}
				cfg := w.Config()
				cfg.ExcludeDirectChats = true
				w.Configure(cfg)
			}}
			job = inboxjob.New(func() time.Time { return w.Now })
			job.Use(host)
			w.round(job)
			if got := w.threads(job); !strings.Contains(got, inboxjobtest.Direct) {
				t.Fatalf("first round: %q", got)
			}
			w.Now = w.Now.Add(2 * time.Minute)
			w.Say(inboxjobtest.Direct, "ou_example_peer", "More", "", false, 0)
			w.Publish()
			armed = true
			told := w.Told
			w.round(job)
			if looks < look { // the round is over before that look
				break
			}
			if look == 1 && !gone {
				if seen != "" {
					t.Fatalf("handed over %q while the new settings were taken up", seen)
				}
				continue // the round began with the new settings, and is theirs
			}
			noticed++
			if got := w.threads(job); got != "" || w.state(job) == wire.ConnectorStateOk || w.Told == told {
				t.Fatalf("settings gone=%v at look %d: still hands over %q, state %s, told %d times", gone, look, got, w.state(job), w.Told-told)
			}
		}
		if noticed < 5 {
			t.Fatalf("only %d looks at the settings in a round", noticed)
		}
	}

	// After the last read, where only the commit is refused.
	w := newWorld(t)
	w.Configure(w.Config())
	w.Say(inboxjobtest.Direct, "ou_example_peer", "Private", "", false, 0)
	w.Publish()
	host := &changing{Host: w.Host, on: func() {}}
	job := inboxjob.New(func() time.Time { return w.Now })
	job.Use(host)
	w.round(job)
	kept := string(w.Saved("things"))
	host.commit = func() {
		cfg := w.Config()
		cfg.ExcludeDirectChats = true
		w.Configure(cfg)
	}
	w.Now = w.Now.Add(2 * time.Minute)
	w.Say(inboxjobtest.Direct, "ou_example_peer", "More", "", false, 0)
	w.Publish()
	w.round(job)
	if got := w.threads(job); got != "" || w.state(job) == wire.ConnectorStateOk || string(w.Saved("things")) != kept {
		t.Fatalf("a refused commit: still hands over %q, state %s", got, w.state(job))
	}
}

// Each account has its own things and progress. Whoever signs in next finds nothing of the one before: not under the
// same settings, not after they changed, and not after a restart. An account that comes back goes on where it was.
func TestInboxKeepsAccountsApart(t *testing.T) {
	for _, change := range []string{"the sign-in alone", "the settings as well"} {
		w := newWorld(t)
		w.Configure(w.Config())
		w.Say(inboxjobtest.Direct, "ou_example_peer", "Private to A", "", false, 0)
		w.Say(inboxjobtest.Group, "ou_example_peer", "Also to A", "omt_of_a", true, 0)
		w.Comment("ou_example_peer", false)
		w.Publish()
		job := w.start()
		w.round(job)
		ofA, things, progress := w.threads(job), string(w.Saved("things")), string(w.Saved("progress"))
		if !strings.Contains(ofA, inboxjobtest.Direct) || !strings.Contains(things, "Private to A") || !strings.Contains(progress, "omt_of_a") {
			t.Fatalf("account A: %q, %s", ofA, progress)
		}

		w.SignIn("ou_example_other")
		w.Publish()
		w.Now = w.Now.Add(2 * time.Minute)
		if change == "the settings as well" {
			cfg := w.Config()
			cfg.Lang = "ja"
			w.Configure(cfg)
		}
		empty := func(when string) {
			t.Helper()
			if got := w.threads(job); got != "" {
				t.Fatalf("%s: %s hands account B %q", change, when, got)
			}
			for _, name := range []string{"things", "progress"} {
				if got := strings.Replace(string(w.Saved(name)), map[string]string{"things": things, "progress": progress}[name], "", 1); strings.Contains(got, "to A") || strings.Contains(got, "om_") || strings.Contains(got, "omt_") {
					t.Fatalf("%s: %s keeps for account B %s", change, when, got)
				}
			}
		}
		w.round(job)
		empty("the first round")
		start := w.Now.Add(-4 * time.Minute).Format("--start 2006-01-02T15:04") // a new account starts with its own window
		if calls := strings.Join(w.Calls(), "\n"); strings.Count(calls, start) == 0 {
			t.Fatalf("%s: account B went on from A's cursor:\n%s", change, calls)
		}
		w.round(job)
		empty("the next round")
		job = w.start()
		if got := w.threads(job); got != "" {
			t.Fatalf("%s: a new process hands over %q before its first round", change, got)
		}
		w.round(job)
		empty("a restart")

		w.SignIn("ou_example_user")
		w.Publish()
		w.round(job)
		if got := w.threads(job); !strings.Contains(got, inboxjobtest.Direct) {
			t.Fatalf("%s: account A came back to %q", change, got)
		}
	}
}

// Somebody else signs in while a round reads. What that round has is of neither account for certain: it is not kept, and
// what was handed over before is withdrawn.
func TestInboxAccountChangesDuringARound(t *testing.T) {
	w := newWorld(t)
	w.Configure(w.Config())
	w.Say(inboxjobtest.Direct, "ou_example_peer", "Private to A", "", false, 0)
	w.Publish()
	armed, looks := false, 0
	host := &changing{Host: w.Host, on: func() {
		if looks++; armed && looks == 4 { // after the round found out who is signed in
			w.SignIn("ou_example_other")
			w.Say(inboxjobtest.Direct, "ou_example_peer", "Private to B", "", false, 0)
			w.Publish()
		}
	}}
	job := inboxjob.New(func() time.Time { return w.Now })
	job.Use(host)
	w.round(job)
	armed, looks = true, 0
	kept := string(w.Saved("things"))
	w.Now = w.Now.Add(2 * time.Minute)
	w.Say(inboxjobtest.Direct, "ou_example_peer", "More to A", "", false, 0)
	w.Publish()
	w.round(job)
	if got := string(w.Saved("things")); got != kept || w.threads(job) != "" {
		t.Fatalf("kept %s and handed over %q", got, w.threads(job))
	}
}

func (w world) state(job *inboxjob.Job) string {
	w.t.Helper()
	answer, err := job.Handler()(w.t.Context(), "status", json.RawMessage(`{"contribution":"larkinbox"}`))
	if err != nil {
		w.t.Fatal(err)
	}
	return answer.(wire.ConnectorStatus).State
}

// changing is a host whose settings change at a look, or at a commit.
type changing struct {
	*inboxjobtest.Host
	on     func()
	commit func() // before a commit, when set
}

func (h *changing) StorageRequest(ctx context.Context) (wire.StorageRequestResult, error) {
	if h.commit != nil {
		h.commit()
	}
	return h.Host.StorageRequest(ctx)
}

func (h *changing) RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	h.on()
	return h.Host.RecordsGet(ctx, p)
}

// A process that ends between keeping the things and their progress reads the messages again and makes the same things.
// One that ends after both hands the whole set over again. Progress is never ahead of the things.
func TestInboxRestartRecoversUncollectedItems(t *testing.T) {
	for commit := 1; commit <= 2; commit++ {
		for _, after := range []bool{false, true} {
			w := newWorld(t)
			w.Configure(w.Config())
			w.Say(inboxjobtest.Direct, "ou_example_peer", strings.Repeat("long ", 40<<10), "", false, 0) // more than one part
			w.Publish()
			w.KillAt, w.After = commit, after
			job := w.start()
			if err := job.Round(t.Context()); err == nil {
				t.Fatal("the process outlived its end")
			}
			if len(w.Saved("progress")) > 0 && len(w.Saved("things")) == 0 {
				t.Fatal("progress was kept before the things it covers")
			}
			w.KillAt, w.Commits = 0, 0
			job = w.start()
			w.round(job)
			if got := w.threads(job); got != inboxjobtest.Direct || w.Told == 0 {
				t.Fatalf("killed at commit %d (stored: %v): %q after a restart, told %d", commit, after, got, w.Told)
			}
			if !strings.Contains(string(w.Saved("progress")), `"om_0"`) {
				t.Fatalf("progress = %s", w.Saved("progress"))
			}
		}
	}
}

// Only the connector's own contribution is answered, and its status says why nothing is collected.
func TestInboxStatus(t *testing.T) {
	w := newWorld(t)
	job := w.start()
	state := func() string { return w.state(job) }
	if got := state(); got != wire.ConnectorStateNotConfigured {
		t.Errorf("without settings: %s", got)
	}
	w.Configure(w.Config())
	w.Down = true
	w.Publish()
	if err := job.Round(t.Context()); err == nil || state() != wire.ConnectorStateError {
		t.Errorf("a failed round: %v, %s", err, state())
	}
	w.Down = false
	w.Publish()
	w.round(job)
	if got := state(); got != wire.ConnectorStateOk {
		t.Errorf("collecting: %s", got)
	}
	if _, err := job.Handler()(t.Context(), "status", json.RawMessage(`{"contribution":"larksync"}`)); err == nil {
		t.Error("answered for another contribution")
	}
}
