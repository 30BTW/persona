package main

// stateMaxBytes bounds every persisted state file read and write: a watchlist or
// alert list is tiny, and the limit keeps an oversized or hostile file from
// exhausting memory or being written without bound.
const stateMaxBytes = 1 << 20 // 1 MiB
