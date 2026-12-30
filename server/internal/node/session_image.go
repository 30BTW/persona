package node

import (
	"context"
	"encoding/json"
	"errors"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// Bound concurrent full-image decodes on the node, even when a chat opens many previews at once.
var sessionPreviewSlot = make(chan struct{}, 2)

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
	// All image sources use the same renderer, including runtime peers that return raw JSON.
	result, err := n.handleMethod(ctx, method, params)
	if err != nil {
		return nil, err
	}
	var source proto.Image
	switch img := result.(type) {
	case *proto.Image:
		if img == nil {
			return nil, errors.New("missing session image")
		}
		source = *img
	case json.RawMessage:
		if err := json.Unmarshal(img, &source); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("invalid session image")
	}
	select {
	case sessionPreviewSlot <- struct{}{}:
		defer func() { <-sessionPreviewSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return filelocal.PreviewSessionImage(&source, size)
}
