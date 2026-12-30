// Package codexwrapper audits Codex (and the thin Claude/Codex forwarding
// wrappers on PATH) shell scripts before the node launches them: static argv
// and environment analysis, remote/permission/home conflict checks, canonical
// resume target resolution, archive-direct argument planning and the pnpm shim
// recognition. It is node-free shell parsing; the node package owns process,
// home and file orchestration and passes the read/audit callbacks (#33387).
//
//persona:layer library
package codexwrapper
