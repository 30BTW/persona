// Package outboundhook defines the domain-neutral seam through which Core
// asks independent providers to prepare outbound text and to observe delivery.
//
// The seam is deliberately small and carries no channel, vendor or
// product-specific vocabulary. Independent providers supply candidate text and
// delivery observations through it; Core owns the send path and the
// authoritative visible-write airlock, while providers only return candidates.
//
// Invariants:
//
//   - A hook never blocks a send. Every provider call runs under an independent
//     bounded timeout and any timeout, error or panic is logged and bypassed.
//   - Prepare returns candidates only. The caller decides whether a candidate
//     is adopted through the existing visible-write validation; this package
//     never writes, sends or mutates anything itself.
//   - Observe is best effort and asynchronous. A failing observer never affects
//     the caller or another provider.
//
// This package is a contract layer: it holds types, constants and the thin
// fail-open dispatcher. It imports only the standard library so both Core and
// extensions can depend on it.
//
// # Design note on the layer
//
// The contract deliberately exposes exported record fields (the strongly typed
// request and result DTOs above). The domain ratchets count exported-field
// records and named primitives only for application/library/seam packages,
// where a new package starts at a zero baseline that cannot be raised. The
// contract layer is the repository's designated home for these wire-facing
// records and is listed in archguard/testdata/contracts.txt.
//
//persona:layer contract
package outboundhook
