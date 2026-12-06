// Package requestrole is what a request's role header says about who is asking: a device that may do everything, or
// an answer-only one (a watch). The assistant's root package and four of its components read the header the same way,
// so it is one function here rather than a method on each component's Host and a copy in a fifth (#24453).
//
// It computes from the request's own header, so it is a library: it does nothing of its own for an application layer
// to show (docs/server/architecture.md "Layers").
//
//persona:layer library
package requestrole

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// roleFull is a device that may do everything (an answer-only watch may not), as the root's handler.go names it.
const roleFull = "full"

// Full: the request came from a device that may do everything (assistantwire.RoleHeader; none: a test's own request).
func Full(r *http.Request) bool {
	role := r.Header.Get(assistantwire.RoleHeader)
	return role == "" || role == roleFull
}
