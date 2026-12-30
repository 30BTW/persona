// Package sourcereport owns the timers and wait floors for reporting a finished to-do back to its source channel, plus the single serialized report step. Row writes and the source channel stay in the assistant root; this package only owns the scheduling maps, their locks and the run gate.
//
//persona:layer library
package sourcereport
