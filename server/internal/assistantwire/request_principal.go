package assistantwire

import "context"

// HTTPRelayPrincipal is the hub-authenticated authorization facts that do not fit in the relayed role header.
// ScopesKnown is false for an older hub that did not forward the scope inventory; the route itself was still
// authorized by that hub. A direct in-process request has relayed=false and retains the legacy trusted-caller
// behavior only when it carries no external role header.
type HTTPRelayPrincipal struct {
	Scopes      []string
	ScopesKnown bool
}

type httpRelayPrincipalKey struct{}

// WithHTTPRelayPrincipal marks ctx as a hub relay and attaches its trusted scope facts.
func WithHTTPRelayPrincipal(ctx context.Context, p HTTPRelayPrincipal) context.Context {
	p.Scopes = append([]string(nil), p.Scopes...)
	return context.WithValue(ctx, httpRelayPrincipalKey{}, p)
}

// HTTPRelayPrincipalFromContext reports whether ctx came from the hub and returns its trusted facts.
func HTTPRelayPrincipalFromContext(ctx context.Context) (HTTPRelayPrincipal, bool) {
	p, ok := ctx.Value(httpRelayPrincipalKey{}).(HTTPRelayPrincipal)
	return p, ok
}
