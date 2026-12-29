package revision

import "time"

// The view book's test hooks (#43445): what the assistant root's tests take of the book because they still run it
// through the whole Service. Each goes when the last root test that uses it moves into this package.

// SetClockForTest replaces the clock the views read and the factory of the book's timers; nil is the real one.
func (v *View) SetClockForTest(now func() time.Time, after func(d time.Duration, f func())) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.now, v.after = now, after
}

// WaitForTimersForTest waits for every real-clock callback the book scheduled to finish, as the database fixture's
// cleanup does.
func (v *View) WaitForTimersForTest() { v.runs.Wait() }
