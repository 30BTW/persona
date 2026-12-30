// Package jobslot owns one background job at a time for a device module: the
// running job, or the last one, with the cancel handle of the running job. Each
// module keeps its own zero-value Slot; slots are never shared between modules.
//
//persona:layer library
package jobslot

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// jobTimeout bounds one background install/grant/open job. The durations are
// the node's historical ones and stay module-private: an unknown kind gets the
// zero duration, as the former public map lookup did.
func jobTimeout(kind string) time.Duration {
	switch kind {
	case "install":
		return 15 * time.Minute
	case "grant":
		return 10 * time.Minute
	case "open":
		return time.Minute
	default:
		return 0
	}
}

// jobVerb is a job's kind in Chinese, for the "…in progress, wait for it to
// finish" refusal. An unknown kind yields the empty string, as the former
// public map lookup did.
func jobVerb(kind string) string {
	switch kind {
	case "install":
		return "安装"
	case "grant":
		return "请求授权"
	case "open":
		return "打开"
	default:
		return ""
	}
}

// Slot is one background job at a time (an install, a grant…): the running
// one, or the last. The computer-use Cua Driver slot and the browser ego slot
// are separate zero-value instances.
type Slot struct {
	mu     sync.Mutex
	job    *proto.ComputerJob
	cancel context.CancelFunc
}

// Current returns a copy of the slot's running or last job, nil when none ran.
func (s *Slot) Current() *proto.ComputerJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job == nil {
		return nil
	}
	j := *s.job
	return &j
}

// Start runs run in the background as the slot's job of kind; one at a time.
// The running check and the publish happen in the same critical section, so
// concurrent starts cannot both pass. then, when set, runs after a success.
func (s *Slot) Start(kind string, run func(ctx context.Context, step func(string)) error, then func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.job; j != nil && j.State == "running" {
		return fmt.Errorf("正在%s，等它做完", jobVerb(j.Kind))
	}
	timeout := jobTimeout(kind)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	job := &proto.ComputerJob{Kind: kind, State: "running", Started: time.Now().UTC()}
	s.job, s.cancel = job, cancel
	go func() {
		defer cancel()
		err := run(ctx, func(step string) {
			s.mu.Lock()
			job.Step = step
			s.mu.Unlock()
		})
		s.mu.Lock()
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			job.State, job.Step = "cancelled", ""
		case err != nil:
			job.State, job.Error = "failed", err.Error()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				job.Error = "超时（" + timeout.String() + "）"
			}
		default:
			job.State, job.Step = "done", ""
		}
		s.mu.Unlock()
		if job.State == "done" && then != nil {
			then()
		}
	}()
	return nil
}

// CancelInstall stops a running install (a grant or an open waits on the Mac's
// own windows: closing those is the user's).
func (s *Slot) CancelInstall() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.job; j == nil || j.State != "running" || j.Kind != "install" {
		return false
	}
	s.cancel()
	return true
}

// Reset cancels any running job and clears the slot, so a later job starts
// fresh. It is for test teardown (the slots are process singletons); production
// code cancels a job through CancelInstall.
func (s *Slot) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job != nil && s.job.State == "running" && s.cancel != nil {
		s.cancel()
	}
	s.job = nil
	s.cancel = nil
}
