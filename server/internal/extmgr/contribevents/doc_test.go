// Package contribevents holds real-process integration tests for optional contribution registrations between
// extensions and their exported extension points. They live outside the extmgr root package so the root size ratchet
// keeps shrinking; the testkit layer means only tests import it.
//
//persona:layer testkit
package contribevents
