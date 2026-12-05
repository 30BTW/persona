// Package cardburst detects repeated permission and ask interaction storms within the same task or session,
// coalesces redundant user notifications and supervisor wakes, and trips a short-window fail-closed circuit
// breaker when a repeated pattern crosses its burst threshold.
//
// Coalescing and circuit breaking never auto-allow permissions or weaken any security gate: a tripped breaker
// denies permission or plan requests fail-closed with a clear summary so the agent stops looping and the user
// or supervisor can resolve the root cause.
//
//persona:layer application
package cardburst
