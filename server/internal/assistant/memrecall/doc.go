// Package memrecall holds pure helper logic for assistant memory-extension recall:
// per-turn cross-channel deduplication (TurnRecallLedger and TurnDedup), unified
// project-scope matching and leader fallback (EntryProjectMatch and ResolveProject),
// recall term scoring, and stale-while-revalidate cache backoff policy.
//
//persona:layer library
package memrecall
