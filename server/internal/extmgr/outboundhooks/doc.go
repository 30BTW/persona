// Package outboundhooks owns the extension-facing outbound hook adaptation:
// it calls a running extension's prepare/observe methods, validates and
// converts the result, binds provider annotation codes to the neutral card
// hints declared by that installation's effective manifest, and discovers the
// installed owners of each outbound surface for model-route migration.
//
// It reads extension snapshots only and receives the running-process lookup
// from extmgr, so it never imports the manager package. The hub/assistant keep
// the neutral outboundhookwire contract; this package is the only place that
// knows the wire translation and manifest declaration.
//
//persona:layer library
package outboundhooks
