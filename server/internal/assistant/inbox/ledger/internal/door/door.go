// Package door has the key to a ledger without its lock. Only the packages under ledger can name it, and of those only
// ledgertest uses it.
//
//persona:layer library
package door

// Key opens Book.Look.
type Key struct{ key struct{} }
