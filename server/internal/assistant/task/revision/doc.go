// Package revision owns the two pieces of in-memory state that decide when the to-do list is read again and what
// each row is filed under between pushes: the write revision (todopush.Writes plus the settings/category counters
// and the process instance in its ETags) and the list-view book (the stable classes read at each list, the computers
// whose runs changed, the settle and clock timers and their generation). The assistant root keeps the reads,
// projection, pushes and database work; it commits facts to these books through the operations here and can only read
// value snapshots. The write-revision publish lock orders revision changes against the view commits; view state takes
// the view lock first and then the publish lock, as before.
//
//persona:layer application
package revision
