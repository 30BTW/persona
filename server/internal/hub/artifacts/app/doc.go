// Package artifactapp owns the stateful page-data write side of published artifacts: the dual-index pending
// confirmation book, optimistic-version preflight and commit orchestration, the page-state read/write commands,
// the in-memory blob fallback, the buffered view counters and the owner-console and administrator HTTP routes.
//
// The Hub root keeps interactive owner and admin-session admission, bus membership forwarding, push and mesh
// delivery and lifecycle recovery. RegisterRoutes, RegisterStateRoutes and RegisterAdminRoutes mount the HTTP API
// with narrow host adapters; the package keeps the concrete *db.DB binding for artifact queries.
//
//persona:layer application
package artifactapp
