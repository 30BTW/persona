package wire

import "time"

// Saved takes everything a sync keeps, one value at a time and the last sequence at the end. Either sync's storage can
// give it and be filled from it, which is how the sync changes hands.
type Saved interface {
	Cursor(binding, resource, value string, at time.Time) error
	// Index takes a record with its Updated time.
	Index(rec IndexRecord) error
	// Row takes an outbox row under the sequence and time it has. The rows of a kind come in order.
	Row(r Row) error
	// Seq is the last sequence ever handed out, which may be past every row there still is.
	Seq(last int64) error
}
