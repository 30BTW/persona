package node

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/linkwire"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/node/preview/linkbrowser"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

var browserBridgeFor = computerport.Browser

var errBrowserUnavailable = errors.New("ego browser is unavailable on this node: the computer-use module is not built in or is switched off")

func init() {
	nodeRPC(nodeproto.MethodBrowsersList, func(_ *Node, _ context.Context, _ struct{}) (linkwire.BrowsersListReply, error) {
		return linkbrowser.List(), nil
	})
	nodeRPC(nodeproto.MethodOpenURL, func(_ *Node, ctx context.Context, p linkwire.OpenURLRequest) (linkwire.OpenURLReply, error) {
		err := linkbrowser.Open(ctx, linkbrowser.NewRequest(p.URL, string(p.RequestID), string(p.BrowserID), string(p.ProfileID), p.AllowPrivateNetwork))
		if err != nil {
			return linkwire.OpenURLReply{}, err
		}
		return linkwire.OpenURLReply{Opened: true}, nil
	})
}
