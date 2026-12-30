// Package tokens owns per-machine session token synchronization for to-do panes: the latest session rows, the last acknowledged token set and the single in-flight send per machine. It never reads the todo book itself; the root supplies the expected-token calculation and the node send.
//
//persona:layer library
package tokens
