package listpush

import (
	"sync"
)

// BuildFunc builds one complete visible inventory and publishes it. notify says the request came from a send that
// waits for the row; runtime inventory refreshes pass false and keep their generation checks.
type BuildFunc func(notify bool)

// Coalescer runs at most one inventory build at a time and keeps one follow-up request. Asks that arrive while a build
// runs fold into that follow-up, so the last list each ask needs is published without rebuilding once per send.
type Coalescer struct {
	mu       sync.Mutex
	wg       sync.WaitGroup
	stopped  bool
	building bool
	again    bool
	// nextNotify is the mode the queued follow-up must run in.
	nextNotify bool
	current    []chan struct{}
	next       []chan struct{}
	pushed     int
}

// Run starts a build when none is running, or records this ask for the one follow-up build. The returned channel closes
// after a build that starts after this ask has published.
func (c *Coalescer) Run(build BuildFunc, notify bool) <-chan struct{} {
	done := make(chan struct{})
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		close(done)
		return done
	}
	if c.building {
		c.again = true
		c.nextNotify = c.nextNotify || notify
		c.next = append(c.next, done)
		c.mu.Unlock()
		return done
	}
	c.building = true
	c.current = append(c.current, done)
	c.wg.Go(func() {
		for {
			build(notify)
			c.mu.Lock()
			c.pushed++
			for _, ch := range c.current {
				close(ch)
			}
			c.current = nil
			if !c.again {
				c.building = false
				c.mu.Unlock()
				return
			}
			notify, c.nextNotify = c.nextNotify, false
			c.again, c.current, c.next = false, c.next, nil
			c.mu.Unlock()
		}
	})
	c.mu.Unlock()
	return done
}

// Building reports whether a build is currently running.
func (c *Coalescer) Building() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.building
}

// Again reports whether at least one ask arrived during the running build and another is queued.
func (c *Coalescer) Again() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.again
}

// Pushed reports the number of builds that have finished.
func (c *Coalescer) Pushed() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pushed
}

// Drain marks the scheduler stopped and waits for running builds to finish.
func (c *Coalescer) Drain() {
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
	c.wg.Wait()
}
