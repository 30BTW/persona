// Package localext converges the Node-local extension surface domain under
// Plan X+ (tracking issue #33387, W8-1b): the skill catalog/mention/import
// cores, the MCP discovery catalog and caller-cwd core, plugin identity and
// program validation, and the memory card/merge/dream pure cores. It absorbs
// the former one-off node/mcpcatalog and node/memoryselect micro-packages and
// the clearest-boundary pure/read-only logic that used to live as flat files in
// the node root. It also owns the machine-local registrations read once at
// startup (launcher adapters, repository adapters, delivery verifiers) with
// the processes they run, and writes managed rulebook views.
//
// The package is a flat coarse domain: its functions and value types are plain
// logic over injected paths, readers and wire contracts. RPC registration,
// admission and the path guard stay in the node root, which calls this
// package through its exported API.
//
//persona:layer library
package localext
