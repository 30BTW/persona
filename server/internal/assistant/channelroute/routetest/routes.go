package routetest

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// Manager is the assistant under test. R is what a message is handled with: the route it was admitted on, and the
// generation its topic had then.
type Manager[R any] interface {
	// Admit is the reference that a message coming in now gets.
	Admit(channel string, m channel.Message) (R, error)
	// Deliver takes a message in and runs its delivery to the end, as the hub's messages are.
	Deliver(channel string, m channel.Message) error
	// Receive handles m with ref, which can be older than the topic.
	Receive(ref R, m channel.Message) error
	// Route has the next messages of ref's place go to target, and brings ref up to date.
	Route(ref *R, target channel.Target) error
	// Bound is the live conversation of ref's topic, "" when there is none or ref is out of date.
	Bound(ref R) string
	// Settings has the manager write the channels' settings as it has them in memory, and returns them; that can add
	// to a channel's recent conversations.
	Settings() []byte
	Close()
}

// Computer is the node a manager talks to: what it answers, the sessions started on it, and where messages went.
type Computer struct {
	// Listed is told of each started session, for the list the manager reads.
	Listed        func(proto.Session)
	started, sent []string
}

// Main is the main conversation's session.
const Main = "main-chat"

// Sessions are there from the start. They were used last, so they keep their numbers in /list and /agents.
func (*Computer) Sessions() (out []proto.Session) {
	at := time.Now()
	for i, id := range []string{"chat-1", "chat-2", Main, "agent-1", "agent-2"} {
		sess := proto.Session{SessionID: id, MachineID: "server", Title: id, State: proto.StateWorking, UpdatedAt: at.Add(-time.Duration(i) * time.Minute)}
		if sess.Assistant = i < 3; !sess.Assistant {
			sess.Agent = "claude"
		}
		out = append(out, sess)
	}
	return out
}

func (c *Computer) start(assistant bool) proto.Session {
	sess := proto.Session{SessionID: fmt.Sprint("started-", len(c.started)+1), MachineID: "server", Assistant: assistant, Cwd: "/work"}
	c.started = append(c.started, sess.SessionID)
	c.Listed(sess)
	return sess
}

// StartAgent answers a request to start an Agent.
func (c *Computer) StartAgent(string, json.RawMessage) (any, error) {
	return map[string]any{"session": c.start(false)}, nil
}

// StartAssistant answers a request to start an Assistant conversation.
func (c *Computer) StartAssistant(map[string]any) map[string]any {
	return map[string]any{"session_id": c.start(true).SessionID}
}

// Send notes the session of a message sent to an existing one.
func (c *Computer) Send(params map[string]any) {
	c.sent = append(c.sent, params["session_id"].(string))
}

// Channels answers a request for the channels.
func Channels(json.RawMessage) (any, error) {
	var out []channel.View
	for _, id := range channels {
		out = append(out, channel.View{ID: id, Name: id, Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true,
			State: channel.StateConnected, Capabilities: channel.Capabilities{MaxText: 4000, Threads: true}})
	}
	return map[string]any{"channels": out}, nil
}

// Fresh makes a store and a computer of their own, and what starts a manager on them: again for a restart.
type Fresh[R any] func(c *Computer, now func() time.Time) (*platformtest.MemStore, func() Manager[R])

// clock is moved by the test while a manager's background work reads it. The zero clock is at noon.
type clock struct{ passed atomic.Int64 }

func (c *clock) now() time.Time {
	return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).Add(time.Duration(c.passed.Load()))
}

func (c *clock) advance(d time.Duration) { c.passed.Add(int64(d)) }

var channels = []string{"examplechat", "otherchat"}

// place is a channel, or a thread in one.
type place struct{ channel, thread string }

func (p place) kind() string {
	if p.thread == "" {
		return "channel"
	}
	return "thread"
}

type topic struct {
	generation   uint64
	conversation string
}

// routes is the model: a target for each channel, a conversation and a generation for each thread that was used.
// A target is "main", "new" or a session.
type routes struct {
	targets map[string]string
	topics  map[place]topic
}

func (r *routes) move(p place, to string) {
	t := r.topics[p]
	switch {
	case p.thread == "" || to == channel.TargetMain:
		r.targets[p.channel] = to
	case to == channel.TargetNew:
		r.topics[p] = topic{generation: t.generation + 1}
	default:
		r.topics[p] = topic{generation: t.generation, conversation: to}
	}
}

// stored reads the routes out of the channels' settings.
func stored(t rapid.TB, raw []byte) routes {
	t.Helper()
	var prefs map[string]struct {
		Target *channel.Target             `json:"target"`
		Topics assistantwire.ChannelTopics `json:"thread_topics"`
	}
	if err := json.Unmarshal(raw, &prefs); len(raw) > 0 && err != nil {
		t.Fatal(err)
	}
	out := routes{targets: map[string]string{}, topics: map[place]topic{}}
	for _, id := range channels {
		out.targets[id] = channel.TargetMain
		if to := prefs[id].Target; to != nil && to.Kind == channel.TargetConversation {
			out.targets[id] = to.SessionID
		} else if to != nil {
			out.targets[id] = to.Kind
		}
		for thread, topicID := range prefs[id].Topics.Aliases {
			at := prefs[id].Topics.Entities[topicID]
			out.topics[place{id, thread}] = topic{at.Generation, string(at.Binding.SessionID)}
		}
	}
	return out
}

// held is a reference somebody still has, with what the model knows of it.
type held[R any] struct {
	place
	ref        R
	generation uint64
}

// routing is one run of the state machine: the model beside the manager.
type routing[R any] struct {
	want     routes
	computer *Computer
	store    *platformtest.MemStore
	open     func() Manager[R]
	manager  Manager[R]
	held     []held[R]
	messages int
}

func (r *routing[R]) message(thread, text string) channel.Message {
	r.messages++
	return channel.Message{ID: fmt.Sprint("m", r.messages), Thread: thread, Text: text, Owner: new(true)}
}

func (r *routing[R]) admit(t *rapid.T, p place) held[R] {
	ref, err := r.manager.Admit(p.channel, r.message(p.thread, "Hello"))
	if err != nil {
		t.Fatal(err)
	}
	r.used(p)
	return held[R]{p, ref, r.want.topics[p].generation}
}

// used: the first message of a thread gives it a topic without a conversation.
func (r *routing[R]) used(p place) {
	if _, ok := r.want.topics[p]; p.thread != "" && !ok {
		r.want.topics[p] = topic{generation: 1}
	}
}

func (r *routing[R]) current(h held[R]) bool {
	return h.thread == "" || h.generation == r.want.topics[h.place].generation
}

// says has do hand the manager text from p, and moves the model by what the text means.
func (r *routing[R]) says(t *rapid.T, p place, text string, do func(m channel.Message) error) {
	started, sent := len(r.computer.started), len(r.computer.sent)
	if err := do(r.message(p.thread, text)); err != nil {
		t.Fatalf("%q in %v: %v", text, p, err)
	}
	starts, sends, goes := []string(nil), []string(nil), ""
	if to := commands[text]; to != "" {
		r.want.move(p, to)
	} else if text == startAgent {
		goes = channel.TargetNew
	} else {
		if text == newWithWords {
			r.want.move(p, channel.TargetNew)
		}
		goes = r.want.targets[p.channel]
		if p.thread != "" {
			goes = r.want.topics[p].conversation
		}
	}
	switch goes {
	case "":
		if commands[text] != "" {
			break
		}
		fallthrough // a thread without a conversation starts one
	case channel.TargetNew:
		id := fmt.Sprint("started-", started+1)
		starts = []string{id}
		r.want.move(p, id)
	case channel.TargetMain:
		sends = []string{Main}
	default:
		sends = []string{goes}
	}
	if got := r.computer.started[started:]; !slices.Equal(got, starts) {
		t.Fatalf("%q in %v started %q, want %q", text, p, got, starts)
	}
	if got := r.computer.sent[sent:]; !slices.Equal(got, sends) {
		t.Fatalf("%q in %v was sent to %q, want %q", text, p, got, sends)
	}
}

const (
	startAgent   = "/start Fix the build"
	newWithWords = "/new Another matter"
	ordinary     = "Go on"
)

// commands are those that only switch, with where to.
var commands = map[string]string{"/list 1": "chat-1", "/list 2": "chat-2", "/agents 1": "agent-1", "/agents 2": "agent-2",
	"/main": channel.TargetMain, "/new": channel.TargetNew}

var (
	texts  = append(slices.Sorted(maps.Keys(commands)), startAgent, newWithWords, ordinary)
	places = rapid.Custom(func(t *rapid.T) place {
		return place{rapid.SampledFrom(channels).Draw(t, "channel"), rapid.SampledFrom([]string{"", "a", "b"}).Draw(t, "thread")}
	})
	targets = map[string]channel.Target{
		channel.TargetMain: {Kind: channel.TargetMain},
		channel.TargetNew:  {Kind: channel.TargetNew},
		"chat-1":           {Kind: channel.TargetConversation, MachineID: "server", SessionID: "chat-1"},
		"agent-2":          {Kind: channel.TargetConversation, MachineID: "server", SessionID: "agent-2"},
	}
)

// refused: a reference from before a /new neither moves nor records anything.
func (r *routing[R]) refused(t *rapid.T, what string, do func() error) {
	before, _ := r.store.Raw("channels")
	started, sent := len(r.computer.started), len(r.computer.sent)
	if err := do(); err == nil {
		t.Fatalf("%s with an outdated reference went through", what)
	}
	if after, _ := r.store.Raw("channels"); !bytes.Equal(before, after) || len(r.computer.started) != started || len(r.computer.sent) != sent {
		t.Fatalf("%s with an outdated reference changed something: %s, then %s", what, before, after)
	}
}

// butRecent are the settings without the recent conversations, and without channels that have nothing else.
func butRecent(t *rapid.T, raw []byte) map[string]map[string]any {
	var all map[string]map[string]any
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	for id, p := range all {
		if delete(p, "recent"); len(p) == 0 {
			delete(all, id)
		}
	}
	return all
}

func (r *routing[R]) check(t *rapid.T) {
	raw, _ := r.store.Raw("channels")
	if got := stored(t, raw); !maps.Equal(got.targets, r.want.targets) || !maps.Equal(got.topics, r.want.topics) {
		t.Fatalf("stored %v\nwant   %v", got, r.want)
	}
	if got := r.manager.Settings(); len(raw) > 0 && !reflect.DeepEqual(butRecent(t, got), butRecent(t, raw)) {
		t.Fatalf("in memory %s\nstored    %s", got, raw)
	}
	for _, h := range r.held {
		want := ""
		if r.current(h) {
			want = r.want.topics[h.place].conversation
		}
		if got := r.manager.Bound(h.ref); got != want {
			t.Fatalf("a reference to %v of generation %d finds %q, want %q", h.place, h.generation, got, want)
		}
	}
}

// Routes is where messages go, against the smallest model of it. Whatever is said in two channels and their threads,
// with references old and new and across restarts: a switch in a thread moves that thread alone, /main moves the
// channel, only /new advances a thread's generation, by one, and an outdated reference does nothing.
func Routes[R any](t *testing.T, fresh Fresh[R]) {
	hits := map[string]int{}
	rapid.Check(t, func(t *rapid.T) {
		var at clock
		r := &routing[R]{computer: &Computer{}, want: stored(t, nil)}
		r.store, r.open = fresh(r.computer, at.now)
		r.manager = r.open()
		defer func() { r.manager.Close() }()
		// pick is a reference to work with: one held since some time ago, or a new one.
		pick := func(t *rapid.T) *held[R] {
			if n := len(r.held); n > 0 && rapid.Bool().Draw(t, "held") {
				return &r.held[rapid.IntRange(0, n-1).Draw(t, "which")]
			}
			r.held = append(r.held, r.admit(t, places.Draw(t, "place")))
			return &r.held[len(r.held)-1]
		}
		t.Repeat(map[string]func(*rapid.T){
			"": r.check,
			"deliver": func(t *rapid.T) {
				p, text := places.Draw(t, "place"), rapid.SampledFrom(texts).Draw(t, "text")
				r.used(p)
				r.says(t, p, text, func(m channel.Message) error { return r.manager.Deliver(p.channel, m) })
				hits["deliver "+text+" "+p.kind()]++
			},
			"receive": func(t *rapid.T) {
				h, text := pick(t), rapid.SampledFrom(texts).Draw(t, "text")
				if !r.current(*h) {
					r.refused(t, text, func() error { return r.manager.Receive(h.ref, r.message(h.thread, text)) })
					hits["outdated receive"]++
					return
				}
				r.says(t, h.place, text, func(m channel.Message) error { return r.manager.Receive(h.ref, m) })
				hits["receive "+text+" "+h.kind()]++
			},
			"route": func(t *rapid.T) {
				h, to := pick(t), rapid.SampledFrom(slices.Sorted(maps.Keys(targets))).Draw(t, "to")
				if !r.current(*h) {
					r.refused(t, "a switch to "+to, func() error { return r.manager.Route(&h.ref, targets[to]) })
					hits["outdated route "+to]++
					return
				}
				if err := r.manager.Route(&h.ref, targets[to]); err != nil {
					t.Fatalf("switch %v to %s: %v", h.place, to, err)
				}
				r.want.move(h.place, to)
				h.generation = r.want.topics[h.place].generation // the reference was brought up to date
				hits["route "+to+" "+h.kind()]++
			},
			"later": func(t *rapid.T) {
				at.advance(time.Duration(rapid.IntRange(1, 60).Draw(t, "minutes")) * time.Minute)
			},
			"restart": func(t *rapid.T) {
				r.manager.Close()
				r.manager = r.open()
				hits["restart"]++
			},
		})
	})
	if rounds, err := strconv.Atoi(flag.Lookup("rapid.checks").Value.String()); err != nil || rounds < 100 || testing.Short() || t.Failed() {
		return // too few rounds to ask for all of them
	}
	// The generator reached every way to say or route each thing.
	want := []string{"outdated receive", "restart"}
	for to := range targets {
		want = append(want, "outdated route "+to)
	}
	for _, kind := range []string{"channel", "thread"} {
		for _, text := range texts {
			want = append(want, "deliver "+text+" "+kind, "receive "+text+" "+kind)
		}
		for to := range targets {
			want = append(want, "route "+to+" "+kind)
		}
	}
	for _, name := range want {
		if hits[name] == 0 {
			t.Errorf("never tried: %s", name)
		}
	}
}

// Reset follows one topic by its opaque and its structured key: both name the same topic, a failed write changes
// nothing, and /new drops the conversation for both, for good. A failed write is an error that is writeFailed too.
func Reset[R any](t *testing.T, dual channel.Message, topicKey string, writeFailed error, fresh Fresh[R]) {
	var at clock
	store, open := fresh(&Computer{}, at.now)
	m := open()
	defer func() { m.Close() }()
	admit := func(msg channel.Message) R {
		t.Helper()
		ref, err := m.Admit("examplechat", msg)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	to := func(session string) channel.Target {
		return channel.Target{Kind: channel.TargetConversation, MachineID: "server", SessionID: session}
	}
	want := func(raw []byte, conversation string, generation uint64) {
		t.Helper()
		var prefs map[string]struct {
			Threads map[string]*assistantwire.ChannelThreadBinding `json:"threads"`
			Topics  assistantwire.ChannelTopics                    `json:"thread_topics"`
		}
		if err := json.Unmarshal(raw, &prefs); err != nil {
			t.Fatal(err)
		}
		got := prefs["examplechat"]
		id := got.Topics.Aliases[dual.Thread]
		if len(got.Topics.Entities) != 1 || len(got.Topics.Aliases) != 2 || got.Topics.Aliases[topicKey] != id {
			t.Fatalf("topic book %+v, want one topic and two aliases", got.Topics)
		}
		if topic := got.Topics.Entities[id]; topic.Generation != generation || string(topic.Binding.SessionID) != conversation {
			t.Fatalf("topic %+v, want %q in generation %d", topic, conversation, generation)
		}
		for _, key := range []string{dual.Thread, topicKey} { // as older managers read it
			b := got.Threads[key]
			if conversation == "" && b != nil || conversation != "" && (b == nil || string(b.SessionID) != conversation || !b.At.Equal(at.now())) {
				t.Fatalf("binding %q = %+v, want %q at %v", key, b, conversation, at.now())
			}
		}
	}
	raw := func() []byte { b, _ := store.Raw("channels"); return b }

	structured := admit(dual)
	if err := m.Route(&structured, to("first")); err != nil {
		t.Fatal(err)
	}
	legacy := admit(channel.Message{Thread: dual.Thread})
	if got := m.Bound(legacy); got != "first" {
		t.Fatalf("the opaque key finds %q", got)
	}
	want(raw(), "first", 1)
	at.advance(time.Hour)
	if err := m.Route(&legacy, to("second")); err != nil {
		t.Fatal(err)
	}
	want(raw(), "second", 1)

	before, failure := raw(), errors.New("synthetic binding write failure")
	store.FailPuts(failure)
	if err := m.Route(&legacy, channel.Target{Kind: channel.TargetNew}); !errors.Is(err, failure) || !errors.Is(err, writeFailed) {
		t.Fatalf("reset error = %v, want the write failure", err)
	}
	store.FailPuts(nil)
	if !bytes.Equal(raw(), before) {
		t.Fatal("a failed reset changed the stored settings")
	}
	want(m.Settings(), "second", 1)

	if err := m.Route(&legacy, channel.Target{Kind: channel.TargetNew}); err != nil {
		t.Fatal(err)
	}
	if got := m.Bound(structured); got != "" {
		t.Fatalf("the structured key still finds %q", got)
	}
	if m.Route(&structured, to("late")) == nil {
		t.Fatal("a late delivery restored a reset binding")
	}
	m.Close()
	m = open()
	want(m.Settings(), "", 2)
	if got := m.Bound(admit(channel.Message{Thread: dual.Thread})); got != "" {
		t.Fatalf("after a restart the topic finds %q", got)
	}
}
