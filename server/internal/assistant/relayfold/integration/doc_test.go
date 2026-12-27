// Package integration rehearses a manager that is stopped while it delivers messages to a conversation: a process on a
// real database is cut off at a chosen point, a new one recovers from what was saved, and a fake computer that outlives
// both counts how often each message reached the conversation. scripts/test/relay_crash_drill.py runs all of it; the
// ordinary tests run a short part.
//
//persona:layer testkit
package integration
