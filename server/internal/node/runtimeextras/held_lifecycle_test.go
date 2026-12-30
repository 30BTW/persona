package runtimeextras_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What becomes of one try to send a message.
type outcome int

const (
	goesIn    outcome = iota
	fails             // for a reason that passes
	hangs             // until its time is up
	isRefused         // the conversation will never take it
	mayBeIn           // it did, and nobody can tell: the owner is asked to look
	failsIn           // it went in, was recorded, and the call failed after that
	dies              // it went in, and the node ended before it could record that
)

// What becomes of a refused message the manager is asked to keep.
type keeping int

const (
	keeps keeping = iota
	cannot
	losesAnswer // it has it, and the node does not hear so
	isSilent    // for longer than the node waits
)

// heldWorld is one conversation: what the manager's store has of the node's state, what Claude Code took, in order, and what the
// manager lists as not delivered. A node's life ends with its connection; the next one knows the store alone.
type heldWorld struct {
	t      *testing.T
	try    map[string]func(at time.Duration, n int) outcome
	keep   func(at time.Duration, n int) keeping
	begun  time.Time
	mu     sync.Mutex
	store  []byte
	taken  []string
	inFile map[assistantwire.RewindHeldID]bool // by the id each was sent with
	kept   map[assistantwire.RewindHeldID]string
	tries  map[string]int
	asks   int
	end    context.CancelFunc
	dying  chan struct{}
	lost   time.Duration // what the node puts before this never reaches the store
	slow   time.Duration // and what it puts before this is written only then
	late   []byte
	waits  func() bool
	send   func() error // the node's, for a newer message
}

func (w *heldWorld) since() time.Duration { return time.Since(w.begun) }

func (w *heldWorld) held() (out []assistantwire.RewindHeld) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := json.Unmarshal(w.savedLocked(), &out); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *heldWorld) savedLocked() []byte {
	if w.late != nil && w.since() >= w.slow {
		w.store, w.late = w.late, nil
	}
	return w.store
}

func (w *heldWorld) putLocked(raw []byte) {
	switch at := w.since(); {
	case at < w.lost:
	case at < w.slow:
		w.late = raw
	default:
		w.store, w.late = raw, nil
	}
}

// live starts a node on what the store has.
func (w *heldWorld) live() {
	conn, end := context.WithCancel(context.Background())
	ours, its := net.Pipe()
	node, manager := rpc.New("node", ours), rpc.New("manager", its)
	manager.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == "state.load" {
			w.mu.Lock()
			defer w.mu.Unlock()
			return map[string]any{"sessions": map[string]any{"conversation": map[string]any{"rewind_held": json.RawMessage(w.savedLocked())}}}, nil
		}
		var q assistantwire.HeldRefused
		if method != assistantwire.NodeHeldRefused || json.Unmarshal(params, &q) != nil || q.Reason == "" || q.Message.ID == "" {
			w.t.Errorf("%s %s", method, params)
		}
		w.mu.Lock()
		w.asks++
		how := keeps
		if w.keep != nil {
			how = w.keep(w.since(), w.asks)
		}
		if how == keeps || how == losesAnswer {
			w.kept[q.Message.ID] = q.Message.Text
		}
		w.mu.Unlock()
		switch how {
		case isSilent:
			<-ctx.Done()
			return nil, ctx.Err()
		case keeps:
			return struct{}{}, nil
		}
		return nil, errors.New("not now")
	}
	go func() { _ = node.Serve(conn, ours) }()
	go func() { _ = manager.Serve(conn, its) }()
	w.end = func() { end(); _ = ours.Close(); _ = its.Close() }

	mine := w.held()
	var state sync.Mutex
	var directory sessionexec.Directory
	edit := func(ctx context.Context) runtimeextras.HeldEdit {
		return func(change func(*[]assistantwire.RewindHeld) bool) {
			state.Lock()
			defer state.Unlock()
			if !change(&mine) || conn.Err() != nil || ctx.Err() != nil {
				return
			}
			raw, _ := json.Marshal(mine)
			w.mu.Lock()
			defer w.mu.Unlock()
			w.putLocked(raw)
		}
	}
	record := func(ctx context.Context) {
		edit(conn)(func(held *[]assistantwire.RewindHeld) bool { return runtimeextras.PopHeld(ctx, held) })
	}
	send := func(ctx context.Context, m assistantwire.RewindHeld) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.inFile[m.ID] {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w.tries[m.Text]++
		how := goesIn
		if f := w.try[m.Text]; f != nil {
			how = f(w.since(), w.tries[m.Text])
		}
		arrives := func() {
			id, _ := runtimeextras.InputOf(ctx, "").MessageID("fresh")
			w.taken, w.inFile[assistantwire.RewindHeldID(id)] = append(w.taken, m.Text), true
		}
		unlocked := func(f func()) { w.mu.Unlock(); f(); w.mu.Lock() }
		switch how {
		case fails:
			return errors.New("the start failed")
		case hangs:
			unlocked(func() { <-ctx.Done() })
			return ctx.Err()
		case isRefused:
			return &rpc.Error{Code: "file_unavailable", Message: "the file is gone"}
		case mayBeIn:
			arrives()
			return &rpc.Error{Code: "deadline", Message: "no answer", Data: json.RawMessage(`{"delivered":"unknown"}`)}
		case dies:
			arrives()
			end()
			close(w.dying)
			return errors.New("the node ended")
		}
		arrives()
		unlocked(func() { record(ctx) })
		if how == failsIn {
			return errors.New("the list could not be told")
		}
		return nil
	}
	replay := func() error {
		return edit(conn).Run(conn, conn, node, &directory, "conversation", func(string, ...any) {}, send)
	}
	w.waits = func() bool { state.Lock(); defer state.Unlock(); return runtimeextras.HeldWaits(mine) }
	w.send = func() error {
		release, err := runtimeextras.BeginBehindHeld(w.waits, replay, func() (func(), error) { return func() {}, conn.Err() }, i18n.Default)
		if err != nil {
			return err
		}
		release()
		w.mu.Lock()
		defer w.mu.Unlock()
		w.taken = append(w.taken, "newer")
		return nil
	}
	go func() { _ = replay() }()
}

func always(o outcome) func(time.Duration, int) outcome {
	return func(time.Duration, int) outcome { return o }
}

func until(end time.Duration, o outcome) func(time.Duration, int) outcome {
	return func(at time.Duration, _ int) outcome {
		if at < end {
			return o
		}
		return goesIn
	}
}

func first(n int, o outcome) func(time.Duration, int) outcome {
	return func(_ time.Duration, try int) outcome {
		if try <= n {
			return o
		}
		return goesIn
	}
}

// Every message a rewind took back ends once, as delivered or as not delivered, and the delivered ones in their order, ahead of a
// newer message. That holds with nobody sending anything else, whatever fails, however often the node starts again, and while the
// manager is away; and the conversation takes the newer message in minutes, not only once the manager keeps what was refused.
func TestEveryHeldMessageEndsOnce(t *testing.T) {
	const A, B, C = "first", "second", "third"
	type tries = map[string]func(time.Duration, int) outcome
	awayUntil := func(end time.Duration, how keeping) func(time.Duration, int) keeping {
		return func(at time.Duration, _ int) keeping {
			if at < end {
				return how
			}
			return keeps
		}
	}
	for _, tc := range []struct {
		name     string
		try      tries
		keep     func(time.Duration, int) keeping
		lost     time.Duration   // until when what the node puts gets lost
		slow     time.Duration   // until when the store does not write what it is given
		restarts []time.Duration // when the node starts again
		away     time.Duration   // for how long there is no connection then
		in, out  []string
		busy     time.Duration // how long a newer message waits at most
	}{
		{name: "all go in", in: []string{A, B, C}},
		{name: "it fails for a moment", try: tries{A: until(40*time.Second, fails)}, in: []string{A, B, C}, busy: 90 * time.Second},
		{name: "one in the middle fails for a moment", try: tries{B: first(3, fails)}, in: []string{A, B, C}, busy: time.Minute},
		{name: "it fails for good", try: tries{A: always(fails)}, in: []string{B, C}, out: []string{A}, busy: 6 * time.Minute},
		{name: "all fail for good", try: tries{A: always(fails), B: always(fails), C: always(fails)}, out: []string{A, B, C}, busy: 17 * time.Minute},
		{name: "every try runs out of time", try: tries{A: always(hangs)}, in: []string{B, C}, out: []string{A}, busy: 9 * time.Minute},
		{name: "one try runs out of time", try: tries{A: first(1, hangs)}, in: []string{A, B, C}, busy: 4 * time.Minute},
		{name: "it is refused for good", try: tries{A: always(isRefused), C: always(isRefused)}, in: []string{B}, out: []string{A, C}, busy: time.Minute},
		{name: "nobody can tell whether it arrived", try: tries{B: always(mayBeIn)}, in: []string{A, B, C}, out: []string{B}, busy: time.Minute},
		{name: "the call fails after it went in", try: tries{A: always(failsIn), C: always(failsIn)}, in: []string{A, B, C}},
		{name: "the node ends before it noted that it went in", try: tries{A: always(dies)}, in: []string{A, B, C}, busy: time.Minute},
		{name: "and again with the next one", try: tries{A: always(dies), B: always(dies)}, in: []string{A, B, C}, busy: time.Minute},
		{name: "the node starts again and again while it fails", try: tries{A: always(fails)}, restarts: []time.Duration{time.Second, time.Minute, 3 * time.Minute, 4 * time.Minute}, in: []string{B, C}, out: []string{A}, busy: 6 * time.Minute},
		{name: "the manager is away over the time it has", try: tries{A: always(fails)}, restarts: []time.Duration{time.Minute}, away: 20 * time.Minute, in: []string{B, C}, out: []string{A}, busy: 22 * time.Minute},
		{name: "the manager cannot keep it for long", try: tries{A: always(isRefused)}, keep: awayUntil(25*time.Minute, cannot), in: []string{B, C}, out: []string{A}},
		{name: "the manager never answers for long", try: tries{A: always(isRefused)}, keep: awayUntil(25*time.Minute, isSilent), in: []string{B, C}, out: []string{A}},
		{name: "it is refused for good, and that is stored late", try: tries{A: always(isRefused)}, slow: 2 * time.Minute, in: []string{B, C}, out: []string{A}, busy: 3 * time.Minute},
		{name: "the node ends before it is stored that one is given up", try: tries{A: first(1, isRefused)}, lost: 4 * time.Second, restarts: []time.Duration{4 * time.Second}, in: []string{A, B, C}, busy: time.Minute},
		{name: "its time is up while the manager is away, and it could go in by then", try: tries{A: until(2*time.Minute, fails)}, restarts: []time.Duration{time.Minute}, away: 20 * time.Minute, in: []string{B, C}, out: []string{A}, busy: 22 * time.Minute},
		{name: "it went in, the node ended before it noted that, and its time is up", try: tries{A: func(_ time.Duration, n int) outcome {
			return []outcome{fails, dies}[min(n, 2)-1]
		}}, away: 20 * time.Minute, in: []string{A, B, C}, busy: 22 * time.Minute},
		{name: "the manager's answer is lost and the message could go in by then", try: tries{A: until(6*time.Minute, fails)}, keep: func(_ time.Duration, n int) keeping {
			if n < 4 {
				return losesAnswer
			}
			return keeps
		}, in: []string{B, C}, out: []string{A}, busy: 7 * time.Minute},
		{name: "the node ends while the manager is asked", try: tries{A: always(isRefused)}, keep: awayUntil(2*time.Minute, isSilent), restarts: []time.Duration{10 * time.Second, 50 * time.Second}, in: []string{B, C}, out: []string{A}, busy: 2 * time.Minute},
	} {
		for _, asked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, newer message %v", tc.name, asked), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					w := &heldWorld{t: t, try: tc.try, keep: tc.keep, lost: tc.lost, slow: tc.slow, begun: time.Now(), inFile: map[assistantwire.RewindHeldID]bool{}, kept: map[assistantwire.RewindHeldID]string{}, tries: map[string]int{}, dying: make(chan struct{})}
					w.store, _ = json.Marshal([]assistantwire.RewindHeld{{Text: A}, runtimeextras.Hold(runtimeextras.HeldTurnInput(assistantwire.RewindHeld{ClientMsgID: "m2"}), B, nil, false, ""), {Text: C, Supervision: true}})
					w.live()
					stop := time.After(40 * time.Minute)
					over, sent := false, time.Duration(0)
					tick := time.NewTicker(time.Second)
					defer tick.Stop()
					restarts := slices.Clone(tc.restarts)
					for !over {
						select {
						case <-stop:
							over = true
						case <-w.dying: // it ends by itself
							w.dying = make(chan struct{})
							w.end()
							time.Sleep(tc.away) // sleep-ok: advances only the synctest virtual clock
							w.live()
						case <-tick.C:
							if len(restarts) > 0 && w.since() >= restarts[0] {
								restarts = restarts[1:]
								w.end()
								time.Sleep(tc.away) // sleep-ok: advances only the synctest virtual clock
								w.live()
							} else if asked && sent == 0 { // the manager tries it again and again
								if err := w.send(); err == nil {
									sent = w.since()
								} else if code := new(rpc.Error); !errors.As(err, &code) || code.Code != "busy" {
									t.Fatal(err)
								}
							}
						}
					}
					w.end()
					synctest.Wait()
					want := slices.Clone(tc.in)
					if asked {
						want = append(want, "newer")
						if sent > max(tc.busy, 3*time.Second) {
							t.Errorf("the newer one went in after %s", sent)
						}
					}
					if !slices.Equal(w.taken, want) {
						t.Errorf("went in: %v, want %v", w.taken, want)
					}
					var out []string
					for _, text := range w.kept {
						out = append(out, text)
					}
					slices.Sort(out)
					if wantOut := slices.Sorted(slices.Values(tc.out)); !slices.Equal(out, wantOut) {
						t.Errorf("not delivered: %v, want %v", out, wantOut)
					}
					if held := w.held(); len(held) != 0 {
						t.Errorf("still held: %+v", held)
					}
				})
			})
		}
	}
}
