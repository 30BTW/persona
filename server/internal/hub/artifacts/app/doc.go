// Package artifactapp owns the stateful page-data write side of published artifacts: the dual-index pending
// confirmation book, optimistic-version preflight and commit orchestration, the page-state read/write commands,
// the in-memory blob fallback, the buffered view counters and the owner-console HTTP routes.
//
// The Hub root keeps interactive owner admission, bus membership forwarding, mesh delivery and lifecycle
// recovery. RegisterRoutes mounts the owner artifact and draft API with narrow host adapters; the package keeps
// the concrete *db.DB binding for owner queries.
//
//persona:layer application
package artifactapp
