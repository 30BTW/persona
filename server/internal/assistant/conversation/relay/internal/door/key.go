// Package door holds the key to queues without the operations on them. Only packages under conversation/relay can name it,
// and of those only the testkit uses it.
//
//persona:layer library
package door

// Key opens Lines.Open.
type Key struct{ key struct{} }
