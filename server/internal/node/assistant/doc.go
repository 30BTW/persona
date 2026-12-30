// Package assistant owns the processes that run Persona's own conversations on a
// computer: the Claude Code or Codex process (Process), its app-server
// connection (CodexConn), and the tables that say which conversation has which
// (Owner, Residents). Their state is private here. Other packages start from
// NewProcess, ask the Owner by value, and change a process only through the
// operations it names.
//
// The rules around them live here too: compaction, segments, the queue, the
// write boundary, guests, interruption, and a conversation's extension guides
// and instruction files. What they need of the connection's Node reaches them
// through narrow ports. The package never imports the node root.
//
// Lock order: the Node's mutex, then the keeper's, then the recovery registry's,
// then Owner.mu, then Process.mu, then CodexConn.mu. A change of the Owner's tables
// is made with the Node's mutex held as well. A Connection is not called with any of
// the last three held.
//
//persona:layer library
package assistant
