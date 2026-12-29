package devicewire

import (
	"context"
	"encoding/json"
)

// NodeParamsResolver resolves one node call's raw parameters at the device
// boundary, after any switching queue wait and before each actual send attempt.
type NodeParamsResolver func(context.Context, string, json.RawMessage) (json.RawMessage, error)

type nodeParamsResolverKey struct{}

// WithNodeParamsResolver installs a per-call resolver for raw node parameters.
func WithNodeParamsResolver(ctx context.Context, resolve NodeParamsResolver) context.Context {
	if resolve == nil {
		return ctx
	}
	return context.WithValue(ctx, nodeParamsResolverKey{}, resolve)
}

// ResolveNodeParams runs the installed resolver for a raw node call, if any.
func ResolveNodeParams(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	resolve, _ := ctx.Value(nodeParamsResolverKey{}).(NodeParamsResolver)
	if resolve == nil || len(params) == 0 {
		return params, nil
	}
	return resolve(ctx, method, params)
}

// DeferredParamsTransport marks a transport that runs ResolveNodeParams itself
// at the send boundary after any switching queue wait.
type DeferredParamsTransport interface {
	DefersNodeParams() bool
}

// DefersNodeParams reports whether the active transport (primary when non-nil,
// otherwise fallback) resolves deferred node parameters at send time.
func DefersNodeParams(primary, fallback any) bool {
	target := primary
	if target == nil {
		target = fallback
	}
	t, ok := target.(DeferredParamsTransport)
	return ok && t.DefersNodeParams()
}

// ResolveIfImmediate resolves params now unless target resolves deferred node
// parameters itself at the send boundary.
func ResolveIfImmediate(ctx context.Context, target any, method string, params json.RawMessage) (json.RawMessage, error) {
	if DefersNodeParams(target, nil) {
		return params, nil
	}
	return ResolveNodeParams(ctx, method, params)
}
