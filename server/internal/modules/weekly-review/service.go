package weeklyreview

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// jobName is the module's one loop: it prepares the reviews asked for and the scheduled ones, one at a time.
const jobName = "weekly-review"

// tick is how often the loop looks at the schedule.
const tick = 30 * time.Second

// service is the module at run time. The routes write a review as preparing and wake the loop; the loop prepares it.
type service struct {
	port modapi.WeeklyReviewPort
	logf func(format string, args ...any)
	now  func() time.Time
	// mu serializes the changes to the records (a route's and the loop's), so the index never loses a line.
	mu sync.Mutex
	// callMu serializes the meeting's clock and Call me now (call.go), so one booked time never rings twice; a call
	// can take a while to ring, so it is not mu.
	callMu sync.Mutex
	wake   chan struct{}
	// digested is the last date the daily digest kept, digestRetryAt when it tries again after a failure; only the
	// loop reads and writes them.
	digested      string
	digestRetryAt time.Time
}

func newService(port modapi.WeeklyReviewPort, logf func(format string, args ...any)) *service {
	return &service{port: port, logf: logf, now: time.Now, wake: make(chan struct{}, 1)}
}

func (s *service) records() records { return records{port: s.port} }

// errNoPort: the core gave no port (a registration-only test); every route answers 503.
var errNoPort = errors.New("the weekly review has no store")

// begin writes the review of the window ending at end as preparing (a new version when the week has one) and wakes
// the loop, answering the record as written. A review of that week still being prepared is answered as it is.
func (s *service) begin(ctx context.Context, end time.Time) (assistantwire.WeeklyReview, error) {
	if s.port == nil {
		return assistantwire.WeeklyReview{}, errNoPort
	}
	loc := s.port.Location(ctx)
	from, to, id, week := windowAt(end, loc)
	s.mu.Lock()
	defer s.mu.Unlock()
	old, found, err := s.records().review(ctx, id)
	if err != nil {
		return old, err
	}
	if found && old.State == assistantwire.WeeklyReviewStatePreparing {
		return old, nil
	}
	r := assistantwire.WeeklyReview{
		ID: id, State: assistantwire.WeeklyReviewStatePreparing, From: stamp(from, loc), To: stamp(to, loc),
		Version: old.Version + 1, Title: i18n.T(s.lang(ctx), "weekly-review.title", i18n.Args{"week": week}),
		UpdatedAt: stamp(s.now(), loc), Meeting: old.Meeting, // a meeting booked stays booked
	}
	if err := s.records().put(ctx, r); err != nil {
		return r, err
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return r, nil
}

func (s *service) lang(ctx context.Context) i18n.Lang { return i18n.Resolve(s.port.Lang(ctx)) }

// run is the loop (modapi.Host.AddBackgroundJob): it prepares what a route or the schedule asked for, including a
// review left preparing when the manager last stopped.
func (s *service) run(ctx context.Context) error {
	if s.port == nil {
		return nil
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for ctx.Err() == nil {
		s.schedule(ctx)
		s.prepareWaiting(ctx)
		if ctx.Err() == nil {
			s.digestDaily(ctx)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.wake:
		case <-t.C:
		}
	}
	return nil
}

// schedule begins this week's review when its weekly moment has come, not more than scheduledLate ago, and neither
// the schedule nor the owner prepared one since then.
func (s *service) schedule(ctx context.Context) {
	set := settingsOf(s.port.Setting(ctx))
	if !set.Enabled {
		return
	}
	minutes, _ := clockOf(set.Time) // checked when stored
	loc := s.port.Location(ctx)
	now := s.now()
	due := dueIn(now, loc, set.Weekday, minutes)
	if now.Before(due) {
		// A Sunday evening schedule's late window crosses midnight into Monday of the next ISO week.
		due = dueIn(now.In(zoneOrUTC(loc)).AddDate(0, 0, -7), loc, set.Weekday, minutes)
	}
	if now.Before(due) || now.Sub(due) > scheduledLate {
		return
	}
	_, _, id, _ := windowAt(due, loc)
	last, err := s.records().scheduled(ctx)
	if err != nil {
		s.logf("schedule: read the last scheduled week: %v", err)
		return
	}
	if last == id {
		return
	}
	if r, found, err := s.records().review(ctx, id); err == nil && found && !reviewedBefore(r, due) {
		// The owner prepared this week's review since its moment came: it stands as this week's.
		s.markScheduled(ctx, id)
		return
	}
	if _, err := s.begin(ctx, due); err != nil {
		s.logf("schedule: begin %s: %v", id, err)
		return
	}
	s.markScheduled(ctx, id)
}

func (s *service) markScheduled(ctx context.Context, id assistantwire.WeeklyReviewID) {
	if err := s.records().markScheduled(ctx, id); err != nil {
		s.logf("schedule: keep %s as scheduled: %v", id, err)
	}
}

// reviewedBefore says whether r was last prepared before t (or its time does not read).
func reviewedBefore(r assistantwire.WeeklyReview, t time.Time) bool {
	at, err := time.Parse(time.RFC3339, r.UpdatedAt)
	return err != nil || at.Before(t)
}

// prepareWaiting prepares every review in the index that is still preparing, newest first.
func (s *service) prepareWaiting(ctx context.Context) {
	idx, err := s.records().list(ctx)
	if err != nil {
		s.logf("read the reviews: %v", err)
		return
	}
	for _, line := range idx.Reviews {
		if ctx.Err() != nil {
			return
		}
		if line.State != assistantwire.WeeklyReviewStatePreparing {
			continue
		}
		s.prepare(ctx, line.ID)
	}
}

// prepare puts the review id together and saves it ready (or failed), unless a newer version replaced it meanwhile.
func (s *service) prepare(ctx context.Context, id assistantwire.WeeklyReviewID) {
	r, found, err := s.records().review(ctx, id)
	if err != nil || !found || r.State != assistantwire.WeeklyReviewStatePreparing {
		if err != nil {
			s.logf("read %s: %v", id, err)
		}
		return
	}
	from, err1 := time.Parse(time.RFC3339, r.From)
	to, err2 := time.Parse(time.RFC3339, r.To)
	loc := zoneOrUTC(s.port.Location(ctx))
	l := s.lang(ctx)
	out := r
	if err := errors.Join(err1, err2); err != nil {
		out.State, out.Problem = assistantwire.WeeklyReviewStateFailed, i18n.T(l, "weekly-review.problem_window")
	} else {
		from, to = from.In(loc), to.In(loc)
		in := s.gather(ctx, l, loc, from, to)
		if ctx.Err() != nil {
			return
		}
		out.Pages, out.Sources = pagesOf(l, loc, from, to, in)
		out.State = assistantwire.WeeklyReviewStateReady
		if in.narrate() {
			out.Pages = s.narrate(ctx, l, out.Pages, in.digests)
		}
		if in.nothingRead() {
			out.State, out.Problem, out.Pages = assistantwire.WeeklyReviewStateFailed, i18n.T(l, "weekly-review.problem_unreadable"), nil
		}
	}
	out.UpdatedAt = stamp(s.now(), loc)
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, found, err := s.records().review(ctx, id); err != nil || !found || cur.Version != r.Version {
		return // asked again while it was put together: the newer version is prepared next
	}
	if err := s.records().put(ctx, out); err != nil {
		s.logf("save %s: %v", id, err)
		return
	}
	s.announce(ctx, out, l, loc)
}

// announce pushes the owner once when the week's scheduled review is ready; a tap opens it, with its meeting times
// (#19126). A review the owner prepared by hand is not pushed: they are on its page. s.mu is held.
func (s *service) announce(ctx context.Context, r assistantwire.WeeklyReview, l i18n.Lang, loc *time.Location) {
	if r.State != assistantwire.WeeklyReviewStateReady {
		return
	}
	if week, err := s.records().scheduled(ctx); err != nil || week != r.ID {
		return
	}
	if done, err := s.records().pushed(ctx); err != nil || done == r.ID {
		return
	}
	end, err := time.Parse(time.RFC3339, r.To)
	if err != nil {
		return
	}
	_, _, _, week := windowAt(end, loc)
	title := i18n.T(l, "weekly-review.ready_push_title", i18n.Args{"week": week})
	if err := s.port.Push(ctx, modapi.WeeklyReviewPush{Title: title, Body: i18n.T(l, "weekly-review.ready_push_body"), Link: reviewLink(r.ID),
		Key: "ready:" + string(r.ID)}); err != nil {
		s.logf("push %s: %v", r.ID, err)
		return
	}
	if err := s.records().markPushed(ctx, r.ID); err != nil {
		s.logf("keep %s as pushed: %v", r.ID, err)
	}
}

// gather reads what the settings let the review read over [from, to): the to-dos and message times as they are, the
// rest through the days' digests (up to now, for a window that has not ended).
func (s *service) gather(ctx context.Context, l i18n.Lang, loc *time.Location, from, to time.Time) facts {
	set := settingsOf(s.port.Setting(ctx))
	in := facts{todosOn: set.Sources.Todos, assistantOn: set.Sources.Assistant, content: contentOf(set.Sources)}
	if in.content.any() {
		until := to
		if now := s.now(); now.Before(until) {
			until = now
		}
		in.digests, in.digestErr = s.weekDigests(ctx, in.content, l, loc, from, until)
	}
	if in.todosOn {
		in.todos, in.todosErr = s.port.Todos(ctx)
		if in.todosErr != nil {
			s.logf("read the to-dos: %v", in.todosErr)
		}
	}
	if in.assistantOn {
		in.messages, in.messagesErr = s.port.OwnerMessages(ctx, from, to)
		if in.messagesErr != nil {
			s.logf("read the owner's messages: %v", in.messagesErr)
		}
	}
	return in
}
