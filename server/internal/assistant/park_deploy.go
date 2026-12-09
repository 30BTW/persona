package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/update"
)

// parkDeployment binds a wait to one commit of the repository that builds the local hub.
type parkDeployment struct {
	Environment string `json:"environment"`
	Repository  string `json:"repository"`
	Commit      string `json:"commit"`
}

func (d parkDeployment) valid() bool {
	// The local hub only serves Persona builds. A fork's commits can be checked in the serving build manifest.
	return d.Environment == "local_hub" && d.Repository == "nwverse/persona" && fullDeployCommit(d.Commit)
}

func fullDeployCommit(sha string) bool { return update.IsFullCommitSHA(sha) }

type parkDeploymentObservation struct {
	Commit       string    `json:"running_commit,omitempty"`
	CheckedAt    time.Time `json:"checked_at,omitzero"`
	PendingSince time.Time `json:"pending_since,omitzero"`
}

func parkedDeployment(p *TaskReview) (parkDeployment, bool) {
	if p == nil || p.Handoff != nil || p.WaitingOn != parkExternalEvent || p.Evidence == nil || p.Evidence.Deploy == nil {
		return parkDeployment{}, false
	}
	d := *p.Evidence.Deploy
	return d, d.valid()
}

func (s *Service) sweepParkDeployments(now time.Time, hub string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if hub == "" || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	s.todos.mu.RLock()
	var tasks []Todo
	for _, t := range s.todos.todos {
		if _, ok := parkedDeployment(todoParking(*t)); ok && taskOpen(*t) {
			tasks = append(tasks, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	if len(tasks) == 0 {
		return
	}
	manifest := s.deployedListFor(hub)
	results := map[parkDeployment]bool{}
	for _, t := range tasks {
		if ctx.Err() != nil {
			return
		}
		held := todoParking(t)
		d, _ := parkedDeployment(held)
		contains, checked := results[d]
		if !checked {
			if !s.parkReadDue("deploy|"+d.Commit+"|"+hub, now) {
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			contains = hub == d.Commit || manifest != nil && strings.EqualFold(manifest.Repository(), d.Repository) && manifest.Contains(d.Commit)
			if !contains {
				in, found, err := s.forge().Contains(cctx, d.Repository, d.Commit, hub)
				contains = in && found && err == nil
			}
			if contains {
				// A compare may take time. Discard it if the running slot changed while checking ancestry.
				current, err := s.runningHubCommit(cctx)
				contains = err == nil && current == hub
			}
			cancel()
			results[d] = contains
		}
		if contains {
			s.applyParkDeployment(ctx, t.ID, held, d, hub, time.Now().UTC())
		}
	}
}

func (s *Service) applyParkDeployment(ctx context.Context, id string, held *TaskReview, d parkDeployment, hub string, at time.Time) {
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		p := v.parking()
		current, bound := parkedDeployment(p)
		t, ok := s.todoNow(id)
		if !ok || !taskOpen(t) || !bound || current != d || !p.At.Equal(held.At) || at.Before(p.At) {
			return false
		}
		p.DeployObservation = parkDeploymentObservation{Commit: hub, CheckedAt: at}
		v.State = reviewPending
		return true
	})
	if err != nil {
		s.logf("task %s: record deployed wait: %v", id, err)
	}
	if changed {
		s.signal(superviseSignal{Todo: id, Kind: sigReview, Key: reviewKey(&v), ParkWake: true})
	}
}

func (v *Supervision) parkDeploymentDetail() string {
	if v == nil || v.State != reviewPending || v.PendingSince == nil || len(v.Reviews) == 0 {
		return ""
	}
	p := &v.Reviews[len(v.Reviews)-1]
	d, bound := parkedDeployment(p)
	o := p.DeployObservation
	if !bound || o.Commit == "" || !o.PendingSince.Equal(v.PendingSince.Truncate(time.Microsecond)) {
		return ""
	}
	return fmt.Sprintf("The local hub build %s contains %s from %s. Reassess the task against its criteria.", o.Commit, d.Commit, d.Repository)
}
