// Package inboxlink is the Inbox's side of the tasks: which item a task came from or is about, and what an item takes
// from its task's progress. Each operation decides and changes the items in one step of the ledger; the caller owns the
// to-dos, the store, the models and the machines, and saves the writes it is handed.
//
//persona:layer application
package inboxlink
