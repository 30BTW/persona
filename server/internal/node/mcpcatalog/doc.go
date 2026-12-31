// Package mcpcatalog decides which MCP servers and tools the node's Agents and
// conversations get: which third-party servers an Agent may load
// (AgentExposure: the owner's agent-mcp-policy.json, what a resume or fork
// keeps, and the Claude flags and generated config that enforce it), who keeps
// an opening tool list, startup tool list diffs, and the bounded recovery state
// for a zero-Persona-MCP start.
//
// The Claude discovery helpers formerly lived in the sibling claudediscovery
// package. They are consolidated here so recreating this package for the MCP
// fallback does not increase the node's direct-child package count.
//
//persona:layer library
package mcpcatalog
