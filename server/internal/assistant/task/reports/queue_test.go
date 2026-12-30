package reports_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/reports"
)

const (
	delay = time.Minute
	retry = 10 * time.Second
)

// chat is the queue's sender: it keeps what it was given and answers as a test says, all delivered without answer.
type chat struct {
	answer func(batch []reports.Report) (left []reports.Report, tried bool)

	mu    sync.Mutex
	sends []string // each batch as "task state text", in the order a card shows it
	last  []reports.Report
	logs  []string
}

func (c *chat) SendReports(batch []reports.Report) ([]reports.Report, bool) {
	batch = slices.Clone(batch)
	reports.Sort(batch)
	var lines []string
	for _, r := range batch {
		lines = append(lines, r.Todo()+" "+r.State()+" "+r.Text())
	}
	c.mu.Lock()
	c.sends, c.last = append(c.sends, strings.Join(lines, "; ")), batch
	c.mu.Unlock()
	if c.answer == nil {
		return nil, true
	}
	return c.answer(batch)
}

func (c *chat) ReportsStopped() bool { return false }

func (c *chat) Logf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logs = append(c.logs, fmt.Sprintf(format, args...))
}

func (c *chat) sent() []string {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sends)
}

func (c *chat) logged() []string {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.logs)
}

func pass(d time.Duration) { time.Sleep(d); synctest.Wait() } // sleep-ok: on the bubble's clock

func add(q *reports.Queue, todo, state, text string) {
	q.Add(reports.New(todo, state, text, nil))
	pass(time.Millisecond) // the next change is a later one
}

func wantSent(t *testing.T, c *chat, want ...string) {
	t.Helper()
	if got := c.sent(); !slices.Equal(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

// Changes within the delay go out together, counted from the first one, with only the latest of each task.
func TestChangesShareOneSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &chat{}
		q := reports.NewQueue(c, delay, retry)
		add(q, "a", reports.Done, "first")
		pass(delay / 2)
		add(q, "a", reports.Failed, "second")
		add(q, "b", reports.Needs, "which?")
		add(q, "c", reports.Failed, "dropped")
		q.Drop("c")
		wantSent(t, c)
		pass(delay / 2)
		wantSent(t, c, "b needs which?; a failed second")
		pass(10 * delay)
		wantSent(t, c, "b needs which?; a failed second")
		add(q, "a", reports.Done, "third")
		pass(delay)
		wantSent(t, c, "b needs which?; a failed second", "a done third")
	})
}

// Only a finished turn still waiting becomes the task's closing, and keeps the Agent's words.
func TestCloseTakesOverAWaitingDoneTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &chat{}
		q := reports.NewQueue(c, delay, retry)
		add(q, "done", reports.Done, "all built")
		add(q, "failed", reports.Failed, "offline")
		for todo, want := range map[string]bool{"done": true, "failed": false, "unknown": false} {
			if got := q.Close(todo); got != want {
				t.Errorf("Close(%s) = %v, want %v", todo, got, want)
			}
		}
		pass(delay)
		wantSent(t, c, "failed failed offline; done closed all built")
		if q.Close("done") {
			t.Error("a report already sent was closed")
		}
	})
}

// A tried send that failed is repeated three times and then given up. One that was not tried costs no attempt.
func TestFailedSendIsRetriedUpToTheLimit(t *testing.T) {
	for _, tried := range []bool{true, false} {
		t.Run(fmt.Sprintf("tried=%v", tried), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &chat{answer: func(batch []reports.Report) ([]reports.Report, bool) { return batch, tried }}
				q := reports.NewQueue(c, delay, retry)
				add(q, "a", reports.Done, "x")
				pass(delay)
				for n := 1; n <= 4; n++ {
					if got := len(c.sent()); got != n {
						t.Fatalf("%d sends, want %d", got, n)
					}
					pass(retry)
				}
				pass(5 * retry)
				sends, logs := len(c.sent()), c.logged()
				if !tried {
					if sends != 10 || len(logs) != 0 {
						t.Fatalf("a deferred batch: %d sends, logs %q; want it kept and sent every %v", sends, logs, retry)
					}
					q.Stop()
					return
				}
				if sends != 4 || !slices.Equal(logs, []string{"bots: report: giving up task a after 4 failed sends"}) {
					t.Fatalf("after giving up: %d sends, logs %q", sends, logs)
				}
				add(q, "a", reports.Done, "y") // a new change has all its attempts again
				pass(delay + 10*retry)
				if got := len(c.sent()); got != 8 {
					t.Fatalf("%d sends after a new change, want 8", got)
				}
			})
		})
	}
}

// The third interrupted turn in a row makes a task stuck, once, however late that is sent.
func TestStuckAfterThreeCuts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		states []string // each sent on its own, or with the ones after it when it ends in "+"
		cuts   int
		stuck  bool
	}{
		{"two", []string{"interrupted", "interrupted"}, 2, false},
		{"three", []string{"interrupted", "interrupted", "interrupted"}, 3, true},
		{"four, the third told", []string{"interrupted", "interrupted", "interrupted", "interrupted"}, 4, false},
		{"four, the third unsent", []string{"interrupted", "interrupted", "interrupted+", "interrupted"}, 4, true},
		{"a finished turn between", []string{"interrupted", "interrupted", "done", "interrupted"}, 1, false},
		{"a closing between", []string{"interrupted", "interrupted", "closed+", "interrupted"}, 1, false},
		{"waiting for the owner between", []string{"interrupted", "interrupted", "needs", "interrupted"}, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &chat{}
				q := reports.NewQueue(c, delay, retry)
				for _, state := range tc.states {
					state, together := strings.CutSuffix(state, "+")
					add(q, "a", state, "x")
					if !together {
						pass(delay)
					}
				}
				c.sent()
				if r := c.last[0]; r.Cuts() != tc.cuts || r.Stuck() != tc.stuck {
					t.Fatalf("cuts %d stuck %v, want %d %v", r.Cuts(), r.Stuck(), tc.cuts, tc.stuck)
				}
			})
		})
	}
}

// A change that arrives while a send is under way waits for its end and stands over the failed one it replaces, which
// leaves it that the task is stuck. The failed report of another task goes out with it.
func TestNewerChangeStandsOverAFailedSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		c := &chat{}
		q := reports.NewQueue(c, delay, retry)
		for range 2 {
			add(q, "a", reports.Interrupted, "early")
			pass(delay)
		}
		c.answer = func(batch []reports.Report) ([]reports.Report, bool) { <-gate; return batch, true }
		add(q, "a", reports.Interrupted, "third cut")
		add(q, "b", reports.Done, "built")
		pass(delay)
		add(q, "a", reports.Interrupted, "fourth cut")
		pass(delay / 2)
		c.answer = nil
		gate <- struct{}{}
		pass(retry)
		wantSent(t, c, "a interrupted early", "a interrupted early", "a interrupted third cut; b done built", "a interrupted fourth cut; b done built")
		if r := c.last[0]; !r.Stuck() || r.Cuts() != 4 {
			t.Fatalf("the newer cut lost that the task is stuck: %+v", r)
		}
		pass(10 * delay)
		if got := len(c.sent()); got != 4 {
			t.Fatalf("%d sends, want 4", got)
		}
	})
}

// Stop drops what waits and says so, without waiting for a send under way; Wait does. Nothing is sent afterwards.
func TestStopDropsWhatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		c := &chat{answer: func(batch []reports.Report) ([]reports.Report, bool) { <-gate; return nil, true }}
		q := reports.NewQueue(c, delay, retry)
		add(q, "a", reports.Done, "x")
		pass(delay)
		add(q, "b", reports.Done, "y")
		add(q, "c", reports.Done, "z")
		q.Stop()
		if got := c.logged(); !slices.Equal(got, []string{"bots: report: stopped with 2 report(s) pending (dropped)"}) {
			t.Fatalf("logged %q", got)
		}
		waited := make(chan struct{})
		go func() { q.Wait(); close(waited) }()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("Wait returned with a send under way")
		default:
		}
		gate <- struct{}{}
		<-waited
		add(q, "d", reports.Done, "late")
		pass(10 * delay)
		wantSent(t, c, "a done x")
	})
}

// Of two changes of a task the one queued later is the newer one, whichever was made first: it stands when the send of
// the other fails.
func TestAChangeQueuedDuringAFailedSendStands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := reports.New("a", reports.Needs, "made first", nil)
		pass(time.Millisecond)
		second := reports.New("a", reports.Needs, "made second", nil)
		pass(time.Millisecond)
		c := &chat{}
		q := reports.NewQueue(c, delay, retry)
		c.answer = func(batch []reports.Report) ([]reports.Report, bool) {
			if len(c.sends) > 1 {
				return nil, true
			}
			q.Add(first)
			return batch, true
		}
		q.Add(second)
		pass(delay)
		wantSent(t, c, "a needs made second")
		pass(retry)
		wantSent(t, c, "a needs made second", "a needs made first")
	})
}
