// Package portability checks the nested Go modules under server/extensions in
// their own directories and test binaries. It is a test-only package: the
// checks run external Go commands against each standalone module, not over the
// server source tree, so they have their own package process and timeout.
//
//persona:layer testkit
package portability
