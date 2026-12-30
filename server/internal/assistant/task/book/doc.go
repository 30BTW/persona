// Package book owns the to-do row value types and the read projections over the rows the assistant keeps. The row
// lock and the in-memory index stay with the root todoBook until the container move; operations here are pure
// functions of the rows, so the root owner takes the lock and calls them inside it, and every result is a snapshot.
//
//persona:layer application
package book
