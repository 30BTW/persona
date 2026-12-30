package node

import (
	"context"
	"encoding/json"
	"errors"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) handleSessionImage(ctx context.Context, params json.RawMessage) (any, error) {
	const method = "session.image"
	var args map[string]json.RawMessage
	if err := json.Unmarshal(params, &args); err != nil {
		return nil, err
	}
	spec, ok := args["preview"]
	if !ok {
		return n.handleMethod(ctx, method, params)
	}
	var size int
	if err := json.Unmarshal(spec, &size); err != nil || size < 0 || size > proto.ThumbMax {
		return nil, errors.New("invalid image preview size")
	}
	// Runtime peers still receive the original-image request they already implement.
	delete(args, "preview")
	params, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	if size == 0 {
		return n.handleMethod(ctx, method, params)
	}
	ctx, cancel := context.WithTimeout(ctx, filelocal.ThumbTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Read the image before taking the decode slot so a slow transcript read on one session
	// never head-of-line blocks image previews for other sessions.
	result, err := n.handleMethod(ctx, method, params)
	if err != nil {
		return nil, err
	}
	return filelocal.PreviewSessionImageBounded(ctx, result, size)
}
