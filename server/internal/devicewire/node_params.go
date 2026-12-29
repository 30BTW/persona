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
