// Package larkgate holds the Lark CLI and command-gate classification, parsing,
// normalization and card wording that the node applies to assistant commands.
//
// It is the node-side Lark gate engine: the decision logic, and what the gate
// remembers. Proxy has the addresses given to assistant processes, what each
// stands for and what was let through once; Always has the routes the user
// allowed for a conversation; CLI has what lark-cli said of its commands. Only
// their methods change them. The node supplies policy snapshots, sessions and
// approvals through Endpoint. The package never imports internal/node, so the
// core kernel and the lark module can both depend on it.
//
//persona:layer application
package larkgate
