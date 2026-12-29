package main

import (
	"errors"
	"log"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona/sdk/go/ext"
)

type servedBuild struct {
	version  uint64
	day      string
	inputs   chan struct{}
	done     chan struct{}
	s        *servedInputs
	inputErr error
}

type servedPublisher struct {
	want, floor         uint64
	notifiedVersion     uint64
	notifiedDay, reason string
	published           *servedInputs
	retryAt             time.Time
	retryDelay          time.Duration
	retryTimer          *time.Timer
	running             bool
	done                chan struct{}
	build               *servedBuild
	builds              map[*servedBuild]struct{}
}

var errServedStale = errors.New("served build superseded by invalidation")

func servedNewer(version uint64, day string, oldVersion uint64, oldDay string) bool {
	return version > oldVersion || version == oldVersion && day > oldDay
}

func (a *app) noteServedChange(invalidate bool, reason string) uint64 {
	a.pubMu.Lock()
	p := &a.servedPub
	p.want++
	version := p.want
	p.reason = reason
	if invalidate {
		p.floor = version
		p.published = nil
		p.retryAt = time.Time{}
		p.retryDelay = 0
		if reason != "local" {
			p.notifiedVersion, p.notifiedDay = version, a.serviceAsOfDay()
		}
	}
	a.pubMu.Unlock()
	return version
}

func (a *app) publishedServed(requestedDay string) *servedInputs {
	a.pubMu.Lock()
	p := &a.servedPub
	s := p.published
	if s != nil && s.version < p.floor {
		s = nil
	}
	if s != nil && requestedDay != "" && s.params.AsOfDay != requestedDay {
		s = nil
	}
	staleDay := s != nil && requestedDay == "" && s.params.AsOfDay != a.serviceAsOfDay()
	a.pubMu.Unlock()
	if staleDay {
		// The old day remains readable; only its background rebuild is due.
		a.resumeServedWorker()
	}
	return s
}

func (a *app) resumeServedWorker() {
	if a == nil {
		return
	}
	a.pubMu.Lock()
	p := &a.servedPub
	launch := !p.running && !a.pubClosed && !a.isDraining() && a.c != nil && a.c.OnPublish != nil
	var done chan struct{}
	if launch {
		p.running = true
		done = make(chan struct{})
		p.done = done
		a.drain.activeWarm.Add(1)
	}
	a.pubMu.Unlock()
	if launch {
		go a.runServedPublisher(done)
	}
}

func (a *app) stopServedWorkerLocked(done chan struct{}) {
	p := &a.servedPub
	if p.done == done {
		p.running = false
		p.done = nil
	}
	close(done)
}

func (a *app) runServedPublisher(done chan struct{}) {
	defer a.drain.activeWarm.Add(-1)
	for {
		a.pubMu.Lock()
		p := &a.servedPub
		today := a.serviceAsOfDay()
		s := p.published
		stop := a.pubClosed || a.isDraining() ||
			s != nil && s.version >= p.want && s.params.AsOfDay == today ||
			p.retryAt.After(time.Now())
		if stop {
			if hook := a.onPublisherExit; hook != nil {
				hook()
			}
			a.stopServedWorkerLocked(done)
			a.pubMu.Unlock()
			return
		}
		a.pubMu.Unlock()
		b := a.ensureServedBuild(today)
		<-b.done
	}
}

func (a *app) ensureServedBuild(day string) *servedBuild {
	a.pubMu.Lock()
	p := &a.servedPub
	created := false
	if p.build == nil || p.build.day != day || p.build.version < p.floor {
		b := &servedBuild{version: p.want, day: day, inputs: make(chan struct{}), done: make(chan struct{})}
		p.build = b
		if p.builds == nil {
			p.builds = make(map[*servedBuild]struct{})
		}
		p.builds[b] = struct{}{}
		created = true
	}
	b := p.build
	a.pubMu.Unlock()
	if created {
		go a.runServedBuild(b)
	}
	return b
}

func (a *app) runServedBuild(b *servedBuild) {
	if hook := a.onWarmMemoryPoolDone; hook != nil {
		defer hook()
	}
	if hook := a.onServedCheckpoint; hook != nil {
		hook("snapshot")
	}
	var inputErr error
	var s *servedInputs
	if a.c == nil || a.c.Live == nil {
		inputErr = &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
	} else if snap := a.c.Live.Snapshot(); snap == nil || snap.State == nil {
		inputErr = &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
	} else {
		s = a.buildServedInputs(snap, b.day)
		if s == nil {
			inputErr = &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
		}
	}
	b.s, b.inputErr = s, inputErr
	close(b.inputs)
	err := inputErr
	if err == nil && a.onWarmBuildError != nil {
		err = a.onWarmBuildError()
	}
	var counts memsrc.Counts
	var auditKey string
	if err == nil {
		counts, auditKey, err = a.warmServedViews(s, b)
		if err != nil {
			log.Printf("enkeep-memory: background memory build failed; keeping the published set: %v", err)
		}
	}
	closed := a.isClosed()
	if err == nil && closed {
		err = errServedStale
	}
	notify, reason := false, ""
	a.pubMu.Lock()
	p := &a.servedPub
	if err == nil {
		s.version = b.version
		if b.version >= p.floor && (p.published == nil || servedNewer(s.version, s.params.AsOfDay, p.published.version, p.published.params.AsOfDay)) {
			p.published = s
			p.retryAt, p.retryDelay = time.Time{}, 0
			if s.version == p.want && s.params.AsOfDay == a.serviceAsOfDay() &&
				servedNewer(s.version, s.params.AsOfDay, p.notifiedVersion, p.notifiedDay) {
				p.notifiedVersion, p.notifiedDay = s.version, s.params.AsOfDay
				notify, reason = true, p.reason
			}
		}
	} else if !errors.Is(err, errServedStale) && b.version >= p.floor && !closed {
		now := time.Now()
		if p.retryDelay <= 0 {
			p.retryDelay = 30 * time.Second
		}
		delay := p.retryDelay
		p.retryDelay = min(delay*2, 5*time.Minute)
		p.retryAt = now.Add(delay)
		p.retryTimer = time.AfterFunc(delay, a.resumeServedWorker)
	}
	if p.build == b {
		p.build = nil
	}
	delete(p.builds, b)
	close(b.done)
	a.pubMu.Unlock()
	if notify && reason != "" {
		a.notifyMemoryChanged(reason)
	}
	if s != nil && s.params.WireApplicability && counts.WireAudit != nil &&
		!(a.selfcardAtlasEnabled() && a.c.St != nil && a.c.St.Dir != "") {
		a.recordWireApplicabilityAudit(a.wireAuditEpoch.Load(), s.snap.Seq, auditKey, counts.WireAudit)
	}
}

func (a *app) waitWarmPool() {
	for {
		a.pubMu.Lock()
		done := a.servedPub.done
		builds := make([]chan struct{}, 0, len(a.servedPub.builds))
		for b := range a.servedPub.builds {
			builds = append(builds, b.done)
		}
		a.pubMu.Unlock()
		if done == nil && len(builds) == 0 {
			return
		}
		if done != nil {
			<-done
		}
		for _, ch := range builds {
			<-ch
		}
	}
}
