// Package record is the Inbox's item as it is stored: one row, with what the handling agent, the suggestion and its send
// attempts keep on it; the item as the list and its own page show it; and the decisions that read or change that one
// row. It takes no lock and does no storage: the inbox's book (package assistant) holds the items and saves them, and a
// method is called under its lock ("Under b.mu").
//
// An item is stored, compared and undone as a whole. The exported fields are the stored ones, so their names, order and
// tags are the row's; what only this process knows stays unexported (runtime.go).
//
//persona:layer application
package record
