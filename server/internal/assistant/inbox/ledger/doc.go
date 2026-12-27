// Package ledger holds the Inbox's items and decides what of them is kept: the items with their lock, the load, the order
// of the saves, the undo of a write that failed, the filings under way, the running round, and the user's rules. It
// calls no model, starts no conversation and names no source: what a flow makes of an item is the flow's, and the ledger
// asks for it through small interfaces (ports.go).
//
// An item is stored and undone as a whole (package record), so one owner writes it. The flows that are still in the
// assistant root change items under the ledger's hold (held.go); that is transitional and closes with #43790.
//
//persona:layer application
package ledger
