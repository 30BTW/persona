// Package usageintegration holds black-box integration tests for compressed and
// uncompressed local usage reading via internal/node's exported PrepareLocalUsage
// entrypoint. Keeping them here avoids growing internal/node's root test footprint.
//
//persona:layer testkit
package usageintegration
