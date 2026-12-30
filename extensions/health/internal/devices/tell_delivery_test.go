package devices

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// tellHost is the Manager as the inbox sees it: it types a key at most once and keeps a receipt from before the send.
type tellHost struct {
	receipts map[string]bool // key -> accepted; a key without one was never sent
	typed    map[string]int
	asked    []string
	lost     []string // keys whose request is still on its way
	// next is how the coming delivery goes; "" is accepted.
	next      string
	lookupErr error
}

func newTellHost() *tellHost {
	return &tellHost{receipts: map[string]bool{}, typed: map[string]int{}}
}

func (h *tellHost) DeliverTell(_ context.Context, cmd TellDeliveryCommand) (TellDeliveryResult, error) {
	h.asked = append(h.asked, cmd.TellID)
	key := cmd.IdempotencyKey
	if accepted, kept := h.receipts[key]; kept {
		if accepted {
			return TellDeliveryResult{Accepted: true, DeliveryID: key}, nil
		}
		return TellDeliveryResult{}, ErrDeliveryUnknown
	}
	switch h.next {
	case "waits":
		return TellDeliveryResult{}, ErrDeliveryDisabled
	case "refused":
		return TellDeliveryResult{}, ErrUnavailable
	case "request lost":
		h.lost = append(h.lost, key)
		return TellDeliveryResult{}, context.DeadlineExceeded
	case "forgotten":
		return TellDeliveryResult{}, ErrDeliveryUnknown
	case "answer lost":
		h.typed[key]++
		h.receipts[key] = true
		return TellDeliveryResult{}, context.DeadlineExceeded
	case "in doubt":
		h.receipts[key] = false
		return TellDeliveryResult{}, ErrDeliveryUnknown
	}
	h.typed[key]++
	h.receipts[key] = true
	return TellDeliveryResult{Accepted: true, DeliveryID: key}, nil
}

// arrive lets the lost requests reach the host after all: it types the ones it has no receipt for.
func (h *tellHost) arrive() {
	for _, key := range h.lost {
		if _, kept := h.receipts[key]; !kept {
			h.typed[key]++
			h.receipts[key] = true
		}
	}
	h.lost = nil
}

func (h *tellHost) TellDeliveryReceipt(_ context.Context, key string) (TellDeliveryReceipt, bool, error) {
	if h.lookupErr != nil { // as the real port: a failed look-up found nothing
		return TellDeliveryReceipt{}, false, h.lookupErr
	}
	accepted, kept := h.receipts[key]
	return TellDeliveryReceipt{Key: key, DeliveryID: key, Accepted: accepted}, kept, nil
}

// faultyTells is a store whose rows cannot be freed, as when a write fails.
type faultyTells struct {
	*MemoryStore
	releaseErr error
}

func (s *faultyTells) ReleaseTellDelivery(ctx context.Context, id string) (Tell, error) {
	if s.releaseErr != nil {
		return Tell{}, s.releaseErr
	}
	return s.MemoryStore.ReleaseTellDelivery(ctx, id)
}

// tellInbox is an inbox on the record store that a restarted extension opens again.
type tellInbox struct {
	*HealthTell
	store TellStore
	host  *tellHost
	clock *devicesRecordClock
}

func newTellInbox(t *testing.T) *tellInbox {
	t.Helper()
	return newTellInboxOn(newDevicesRecordStore(t))
}

func newTellInboxOn(store TellStore) *tellInbox {
	in := &tellInbox{store: store, host: newTellHost(), clock: &devicesRecordClock{now: testNow}}
	in.restart()
	return in
}

func (in *tellInbox) restart() { in.HealthTell = NewHealthTell(in.store, in.host, in.clock) }

// work runs the worker's rounds for d, as far apart as the extension's loop keeps them (lifecycle.go runTellLoop).
func (in *tellInbox) work(t *testing.T, d time.Duration) {
	t.Helper()
	for end := in.clock.now.Add(d); in.clock.now.Before(end); {
		next := 30 * time.Second
		if _, err := in.DeliverPending(t.Context(), 1); err != nil {
			next = 5 * time.Second
		}
		in.clock.now = in.clock.now.Add(next)
	}
}

func (in *tellInbox) say(t *testing.T, client string) string {
	t.Helper()
	got, err := in.Receive(t.Context(), testCaller(t), TellRequest{ClientID: "client-" + client, Text: "words " + client})
	if err != nil {
		t.Fatal(err)
	}
	return got.Tell.ID
}

// leftOver keeps a row as the release before host receipts did.
func (in *tellInbox) leftOver(t *testing.T, id string, change func(*Tell)) {
	t.Helper()
	tell := Tell{ID: id, InstallationID: "install-1", ClientID: "client-" + id, Text: "old words", Source: SourceWatch,
		State: TellReceived, ReceivedAt: in.clock.Now()}
	if change != nil {
		change(&tell)
	}
	if _, created, err := in.store.CreateTell(t.Context(), tell); err != nil || !created {
		t.Fatalf("left-over row: created=%v err=%v", created, err)
	}
}

func (in *tellInbox) row(t *testing.T, id string) Tell {
	t.Helper()
	tell, ok, err := in.store.GetTell(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("row %s: ok=%v err=%v", id, ok, err)
	}
	return tell
}

func TestLostAnswerIsLookedUpNotSentAgain(t *testing.T) {
	in := newTellInbox(t)
	id := in.say(t, "lost-1")
	in.host.next = "answer lost"
	if _, err := in.DeliverPending(t.Context(), 1); err == nil {
		t.Fatal("a lost answer was taken for a delivery")
	}
	if got := in.row(t, id); !got.ReconcileRequired || got.State != TellReceived || got.Attempts != 1 {
		t.Fatalf("after the lost answer: %+v", got)
	}
	in.host.next = ""
	in.restart()
	in.clock.now = in.clock.now.Add(tellRetryInterval)
	round, err := in.DeliverPending(t.Context(), 1)
	if err != nil || round.Delivered != 1 {
		t.Fatalf("round = %+v err=%v", round, err)
	}
	if got := in.row(t, id); got.State != TellDelivered || got.ReconcileRequired || got.DeliveryID != tellDeliveryKey(id) {
		t.Fatalf("after the look-up: %+v", got)
	}
	if len(in.host.asked) != 1 || in.host.typed[tellDeliveryKey(id)] != 1 {
		t.Fatalf("asked %v typed %v", in.host.asked, in.host.typed)
	}
}

func TestLostRequestIsSentOnceTheHostHasNoReceipt(t *testing.T) {
	in := newTellInbox(t)
	id := in.say(t, "request-1")
	in.host.next = "request lost"
	_, _ = in.DeliverPending(t.Context(), 1)
	in.host.next, in.host.lookupErr = "", errors.New("host is away")
	for tries := 2; tries <= 3; tries++ { // a look-up that fails sends nothing, and is a try like one that finds a doubt
		in.clock.now = in.clock.now.Add(tellRetryInterval)
		if _, err := in.DeliverPending(t.Context(), 1); !errors.Is(err, ErrDeliveryUnknown) {
			t.Fatalf("a failed look-up = %v", err)
		}
		if got := in.row(t, id); got.Attempts != tries || got.State != TellReceived || len(in.host.asked) != 1 {
			t.Fatalf("while the host is away: %+v asked %v", got, in.host.asked)
		}
	}
	in.host.lookupErr = nil
	in.clock.now = in.clock.now.Add(tellRetryInterval)
	if _, err := in.DeliverPending(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if got := in.row(t, id); got.State != TellDelivered || in.host.typed[tellDeliveryKey(id)] != 1 {
		t.Fatalf("after the look-up: %+v typed %v", got, in.host.typed)
	}
}

func TestSendInDoubtEndsWithoutAnotherSendAndFreesTheLine(t *testing.T) {
	in := newTellInbox(t)
	first, second := in.say(t, "doubt-1"), in.say(t, "doubt-2")
	in.host.next = "in doubt"
	for range tellMaxAttempts - 1 {
		_, _ = in.DeliverPending(t.Context(), 1)
		if in.row(t, second).State != TellReceived || in.row(t, second).Attempts != 0 {
			t.Fatal("a later sentence overtook one in doubt")
		}
		in.clock.now = in.clock.now.Add(tellRetryInterval)
	}
	in.host.next = ""
	if _, err := in.DeliverPending(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if got := in.row(t, first); got.State != TellFailed || got.LastFailure != tellFailureUnknown || got.Text == "" {
		t.Fatalf("in doubt for good: %+v", got)
	}
	if fmt.Sprint(in.host.asked) != fmt.Sprint([]string{first, second}) || in.row(t, second).State != TellDelivered {
		t.Fatalf("asked %v, second %+v", in.host.asked, in.row(t, second))
	}
}

// Two sentences ten seconds apart, and a host that answers no look-up: the first one ends unconfirmed after its tries,
// and the second still goes out, once, also when the host is back.
func TestFailingLookUpsDoNotCostTheNextSentenceItsTurn(t *testing.T) {
	in := newTellInbox(t)
	first := in.say(t, "pair-1")
	in.host.next, in.host.lookupErr = "answer lost", errors.New("host is away")
	in.work(t, 10*time.Second)
	second := in.say(t, "pair-2")
	in.host.next = ""
	in.work(t, 10*time.Minute)
	if got := in.row(t, first); got.State != TellFailed || got.LastFailure != tellFailureUnknown || got.Attempts != tellMaxAttempts || got.Text == "" {
		t.Fatalf("first: %+v", got)
	}
	if got := in.row(t, second); got.State != TellDelivered {
		t.Fatalf("second: %+v, asked %v", got, in.host.asked)
	}
	in.host.lookupErr = nil
	in.restart()
	in.work(t, 25*time.Hour)
	if fmt.Sprint(in.host.asked) != fmt.Sprint([]string{first, second}) || in.host.typed[tellDeliveryKey(first)] != 1 || in.host.typed[tellDeliveryKey(second)] != 1 {
		t.Fatalf("asked %v typed %v", in.host.asked, in.host.typed)
	}
}

// The round that ends a sentence sends the next one: ten seconds younger, it would be a day old itself a round later.
func TestTheRoundThatEndsASentenceSendsTheNext(t *testing.T) {
	for name, tc := range map[string]struct {
		next      string
		lookupErr error
		want      string
	}{
		"expired":     {next: "waits", want: tellFailureExpired},
		"unconfirmed": {next: "answer lost", lookupErr: errors.New("host is away"), want: tellFailureUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			in := newTellInbox(t)
			first := in.say(t, "ends-1")
			in.host.next, in.host.lookupErr = tc.next, tc.lookupErr
			_, _ = in.DeliverPending(t.Context(), 1)
			in.clock.now = testNow.Add(10 * time.Second)
			second, third := in.say(t, "ends-2"), in.say(t, "ends-3")
			in.host.next = ""
			in.clock.now = testNow.Add(tellPendingTTL)
			round, err := in.DeliverPending(t.Context(), 1)
			if err != nil || round.Attempted != 1 || round.Delivered != 1 {
				t.Fatalf("round = %+v err=%v", round, err)
			}
			if got := in.row(t, first); got.State != TellFailed || got.LastFailure != tc.want {
				t.Fatalf("first: %+v, want %s", got, tc.want)
			}
			if in.row(t, second).State != TellDelivered || in.row(t, third).State != TellReceived {
				t.Fatalf("second %+v third %+v", in.row(t, second), in.row(t, third))
			}
		})
	}
}

func TestHostThatTakesNothingUsesNoAttempt(t *testing.T) {
	in := newTellInbox(t)
	id := in.say(t, "waits-1")
	in.host.next = "waits"
	for range 10 {
		if _, err := in.DeliverPending(t.Context(), 1); !errors.Is(err, ErrDeliveryDisabled) {
			t.Fatalf("err = %v", err)
		}
	}
	if got := in.row(t, id); got.State != TellReceived || got.Attempts != 0 || got.ReconcileRequired {
		t.Fatalf("waiting row: %+v", got)
	}
	in.host.next = ""
	if _, err := in.DeliverPending(t.Context(), 1); err != nil || in.row(t, id).State != TellDelivered {
		t.Fatalf("after the wait: %+v err=%v", in.row(t, id), err)
	}
}

// What an earlier release left behind is never sent by the worker, does not hold up new words, and ends after a day.
func TestLeftOverRowsAreNeverSentByThemselves(t *testing.T) {
	in := newTellInbox(t)
	in.leftOver(t, "queued", nil)
	in.leftOver(t, "tried", func(tell *Tell) {
		tell.Attempts, tell.LastFailure, tell.LastAttemptAt = 3, "unavailable", in.clock.Now()
	})
	in.leftOver(t, "imported-doubt", func(tell *Tell) { tell.ReconcileRequired = true })
	fresh := in.say(t, "fresh-1")
	for range 48 {
		if _, err := in.DeliverPending(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		in.restart()
		in.clock.now = in.clock.now.Add(29 * time.Minute)
	}
	if fmt.Sprint(in.host.asked) != fmt.Sprint([]string{fresh}) {
		t.Fatalf("asked %v, want only %s", in.host.asked, fresh)
	}
	for _, id := range []string{"queued", "tried"} {
		if got := in.row(t, id); got.State != TellReceived {
			t.Fatalf("%s before a day: %+v", id, got)
		}
	}
	in.clock.now = testNow.Add(tellPendingTTL)
	if _, err := in.DeliverPending(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"queued", "tried"} {
		if got := in.row(t, id); got.State != TellFailed || got.LastFailure != tellFailureExpired || got.Text != "old words" {
			t.Fatalf("%s after a day: %+v", id, got)
		}
	}
	if got := in.row(t, "imported-doubt"); got.State != TellReceived || !got.ReconcileRequired {
		t.Fatalf("an imported doubt changed: %+v", got)
	}
	if len(in.host.asked) != 1 {
		t.Fatalf("asked %v", in.host.asked)
	}
}

func TestOwnerMaySendALeftOverRowButNotAnImportedDoubt(t *testing.T) {
	in := newTellInbox(t)
	in.leftOver(t, "queued", nil)
	in.leftOver(t, "other", nil)
	in.leftOver(t, "imported-doubt", func(tell *Tell) { tell.ReconcileRequired = true })
	for _, id := range []string{"queued", "imported-doubt"} {
		if _, err := in.DeliverOne(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(in.host.asked) != "[queued]" || in.row(t, "queued").State != TellDelivered ||
		in.row(t, "imported-doubt").State != TellReceived || in.row(t, "other").State != TellReceived {
		t.Fatalf("asked %v", in.host.asked)
	}
}

// A day later nothing holds the line: a host that never answers a look-up leaves the words unconfirmed, and without a
// receipt they expired, whether or not the row could be freed.
func TestExpiryEndsARowWhateverItsLookUpSays(t *testing.T) {
	for name, tc := range map[string]struct {
		next       string
		lookupErr  error
		releaseErr error
		want       string
	}{
		"look-up keeps failing": {next: "answer lost", lookupErr: errors.New("host is away"), want: tellFailureUnknown},
		"never freed":           {next: "waits", releaseErr: errors.New("write failed"), want: tellFailureExpired},
		"still in doubt":        {next: "in doubt", want: tellFailureUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			store := &faultyTells{MemoryStore: NewMemoryStore(), releaseErr: tc.releaseErr}
			in := newTellInboxOn(store)
			first := in.say(t, "expiry-1")
			in.host.next, in.host.lookupErr = tc.next, tc.lookupErr
			_, _ = in.DeliverPending(t.Context(), 1)
			_, _ = in.DeliverPending(t.Context(), 1)
			if got := in.row(t, first); got.State != TellReceived || !got.ReconcileRequired {
				t.Fatalf("before a day: %+v", got)
			}
			in.host.next = ""
			in.clock.now = testNow.Add(tellPendingTTL)
			second := in.say(t, "expiry-2")
			in.restart()
			for range 3 {
				_, _ = in.DeliverPending(t.Context(), 1)
			}
			if got := in.row(t, first); got.State != TellFailed || got.LastFailure != tc.want || got.Text == "" {
				t.Fatalf("after a day: %+v, want %s", got, tc.want)
			}
			if got := in.row(t, second); got.State != TellDelivered {
				t.Fatalf("the next words still wait: %+v", got)
			}
			if in.host.typed[tellDeliveryKey(first)] > 1 {
				t.Fatalf("typed %v", in.host.typed)
			}
		})
	}
}

// The fifth send may have worked although its answer was lost: it is looked up once more before the row ends, and never
// sent a sixth time. No receipt then is no proof: the request may still be on its way.
func TestLostFifthAnswerIsLookedUpOnceMore(t *testing.T) {
	for name, tc := range map[string]struct {
		fifth     string
		lookupErr error
		state     TellState
		reason    string
	}{
		"it had worked":  {fifth: "answer lost", state: TellDelivered},
		"no receipt yet": {fifth: "request lost", state: TellFailed, reason: tellFailureUnknown},
		"proven unsent":  {fifth: "forgotten", state: TellFailed, reason: tellFailureAttempts},
		"cannot be told": {fifth: "answer lost", lookupErr: errors.New("host is away"), state: TellFailed, reason: tellFailureUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			in := newTellInbox(t)
			id := in.say(t, "fifth-1")
			in.host.next = "refused"
			for range tellMaxAttempts - 1 {
				_, _ = in.DeliverPending(t.Context(), 1)
				in.clock.now = in.clock.now.Add(tellRetryInterval)
			}
			in.host.next = tc.fifth
			_, _ = in.DeliverPending(t.Context(), 1)
			if got := in.row(t, id); got.State != TellReceived || got.Attempts != tellMaxAttempts || got.ReconcileRequired == (tc.fifth == "forgotten") {
				t.Fatalf("after the fifth: %+v", got)
			}
			in.host.next, in.host.lookupErr = "", tc.lookupErr
			in.clock.now = in.clock.now.Add(tellRetryInterval)
			_, _ = in.DeliverPending(t.Context(), 1)
			if got := in.row(t, id); got.State != tc.state || got.LastFailure != tc.reason || tc.state == TellFailed && got.Text == "" {
				t.Fatalf("in the end: %+v", got)
			}
			in.host.arrive()
			in.host.lookupErr = nil
			in.work(t, 25*time.Hour)
			if got := in.row(t, id); len(in.host.asked) != tellMaxAttempts || in.host.typed[tellDeliveryKey(id)] > 1 || got.State != tc.state {
				t.Fatalf("sent %d times, typed %v, row %+v", len(in.host.asked), in.host.typed, got)
			}
		})
	}
}

// Right after the update the owner may press retry on a left-over row the earlier version had just tried.
func TestOwnerRetryOfALeftOverRowDoesNotWait(t *testing.T) {
	in := newTellInbox(t)
	tried := func(tell *Tell) {
		tell.Attempts, tell.LastFailure, tell.LastAttemptAt = 2, "unavailable", in.clock.Now()
	}
	in.leftOver(t, "just-tried", tried)
	in.leftOver(t, "imported-doubt", func(tell *Tell) { tried(tell); tell.ReconcileRequired = true })
	for _, id := range []string{"just-tried", "imported-doubt"} {
		if _, err := in.DeliverOne(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if in.row(t, "just-tried").State != TellDelivered || fmt.Sprint(in.host.asked) != "[just-tried]" {
		t.Fatalf("row %+v asked %v", in.row(t, "just-tried"), in.host.asked)
	}
	fresh := in.say(t, "paced-1")
	in.host.next = "refused"
	_, _ = in.DeliverOne(t.Context(), fresh)
	_, _ = in.DeliverOne(t.Context(), fresh)
	if len(in.host.asked) != 2 {
		t.Fatalf("a row of this version was not paced: %v", in.host.asked)
	}
}

// Any mix of failures, restarts, waits and retries by hand types a sentence at most once, sends nothing left over that
// the owner did not ask for, and says delivered only for what was typed.
func TestTellDeliveryAtMostOnceRapid(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		store := &faultyTells{MemoryStore: NewMemoryStore()}
		in := newTellInboxOn(store)
		in.leftOver(t, "left-over", nil)
		asked := false
		ids := []string{"left-over"}
		for range rapid.IntRange(1, 40).Draw(r, "steps") {
			switch rapid.SampledFrom([]string{"say", "work", "work", "work", "by hand", "restart", "later", "arrive", "host"}).Draw(r, "op") {
			case "say":
				ids = append(ids, in.say(t, fmt.Sprintf("rapid-%d", len(ids))))
			case "work":
				_, _ = in.DeliverPending(t.Context(), 1)
			case "by hand":
				id := rapid.SampledFrom(ids).Draw(r, "row")
				asked = asked || id == "left-over"
				_, _ = in.DeliverOne(t.Context(), id)
			case "restart":
				in.restart()
			case "arrive":
				in.host.arrive()
			case "later":
				in.clock.now = in.clock.now.Add(rapid.SampledFrom([]time.Duration{time.Second, 30 * time.Second, 5 * time.Hour}).Draw(r, "wait"))
			case "host":
				in.host.next = rapid.SampledFrom([]string{"", "waits", "refused", "request lost", "answer lost", "in doubt", "forgotten"}).Draw(r, "next")
				in.host.lookupErr = nil
				if rapid.IntRange(0, 2).Draw(r, "away") == 0 {
					in.host.lookupErr = errors.New("host is away")
				}
				store.releaseErr = nil
				if rapid.IntRange(0, 2).Draw(r, "stuck") == 0 {
					store.releaseErr = errors.New("write failed")
				}
			}
			for _, id := range ids {
				typed, state := in.host.typed[tellDeliveryKey(id)], in.row(t, id).State
				if typed > 1 || state == TellDelivered && typed != 1 {
					r.Fatalf("%s is %s and was typed %d times", id, state, typed)
				}
			}
			if !asked && in.host.typed[tellDeliveryKey("left-over")] > 0 {
				r.Fatal("a left-over row went out by itself")
			}
		}
		// However the host answers from now on, a day ends every row: none holds the line for good.
		in.clock.now = in.clock.now.Add(tellPendingTTL)
		for range 2 * len(ids) {
			_, _ = in.DeliverPending(t.Context(), 1)
		}
		for _, id := range ids {
			if got := in.row(t, id); got.State == TellReceived {
				r.Fatalf("%s still waits after a day: %+v", id, got)
			}
		}
	})
}
