// Package assistant owns the processes that run Persona's own conversations on a
// computer: the Claude Code or Codex process (Process), its app-server
// connection (CodexConn), and the tables that say which conversation has which
// (Table, Residents). Their state is private here. Other packages start from
// NewProcess, ask by value through View, and change a process only through the
// operations it names.
//
// The rules around them live here too: compaction, segments, the queue, the
// write boundary, guests, interruption, and a conversation's extension guides
// and instruction files. What they need of the connection's Node reaches them
// through narrow ports. The package never imports the node root.
//
// Lock order: the Node's mutex, then the keeper's, then Process.mu, then
// CodexConn.mu. An Owner is not called with either of the last two held.
//
//persona:layer library
package assistant
