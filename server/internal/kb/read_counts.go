package kb

import (
	"log"
	"sync"
	"time"
)

// Only these six events can reach the process-wide log. Count actual work at
// the scan site, including failed attempts, independently of logical requests.
const (
	projectRequest = iota
	projectScan
	chatRequest
	chatScan
	directoryRequest
	directoryScan
	readEvents
)

type readTotals [readEvents]uint64

func logReads(start time.Time, n readTotals) {
	log.Printf("kb_reads minute=%d project_requests=%d project_scans=%d chat_requests=%d chat_scans=%d directory_requests=%d directory_scans=%d",
		start.Unix(), n[projectRequest], n[projectScan], n[chatRequest], n[chatScan], n[directoryRequest], n[directoryScan])
}

var processReads = readCounts{emit: logReads}

type readCounts struct {
	mu     sync.Mutex
	start  time.Time
	totals readTotals
	emit   func(time.Time, readTotals)
}

// One timer per active wall-clock minute, even if its last call is followed
// by hours of silence. A late timer must never drain the next minute.
func (c *readCounts) add(event int) {
	c.mu.Lock()
	now := time.Now()
	start := now.Truncate(time.Minute)
	var previous time.Time
	var totals readTotals
	if start.After(c.start) {
		previous, totals = c.start, c.totals
		c.start, c.totals = start, readTotals{}
		time.AfterFunc(start.Add(time.Minute).Sub(now), func() { c.flush(start) })
	}
	c.totals[event]++
	c.mu.Unlock()
	if !previous.IsZero() {
		c.emit(previous, totals)
	}
}

func (c *readCounts) flush(start time.Time) {
	c.mu.Lock()
	if start != c.start {
		c.mu.Unlock()
		return
	}
	// Timers use elapsed time. If the wall clock ran slower, flushing now
	// would split the last requests of this minute into a second line.
	if remaining := time.Until(start.Add(time.Minute)); remaining > 0 {
		time.AfterFunc(remaining, func() { c.flush(start) })
		c.mu.Unlock()
		return
	}
	totals := c.totals
	c.start, c.totals = time.Time{}, readTotals{}
	c.mu.Unlock()
	c.emit(start, totals)
}
