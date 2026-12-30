package larkcli

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	"github.com/nwverse/persona/server/internal/connectorwire"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

// Media re-reads the source message before downloading: an arbitrary client key
// cannot borrow a different message's authorization. The host authenticates and
// caches passive media through its existing connector media route.
func (c *Connector) Media(ctx context.Context, ref string) (connectorwire.Media, error) {
	id, key, ok := strings.Cut(ref, "/")
	if !ok || !inboxread.ImageID(id, "om_") || !inboxread.ImageID(key, "img_") {
		return connectorwire.Media{}, errors.New("invalid image reference")
	}
	m, found, err := c.runner.MessageAs(ctx, "user", id)
	if err != nil {
		return connectorwire.Media{}, conversationError(err)
	}
	media := threadMedia(m)
	if !found || len(media) != 1 || media[0].Ref != ref {
		return connectorwire.Media{}, errors.New("image no longer available")
	}
	if c.MessageExcluded(m) {
		return connectorwire.Media{}, errors.New("image unavailable")
	}
	data, err := c.runner.DownloadImage(ctx, id, key, connectorwire.MediaMost)
	if err != nil {
		return connectorwire.Media{}, conversationError(err)
	}
	mime := http.DetectContentType(data)
	if mime != "image/png" && mime != "image/jpeg" && mime != "image/gif" && mime != "image/webp" {
		return connectorwire.Media{}, errors.New("unsupported image")
	}
	return connectorwire.Media{Mime: mime, Data: data}, nil
}

// threadMedia is a message's image as the hub shows it.
func threadMedia(m adapter.Message) []connectorwire.ThreadMedia {
	var out []connectorwire.ThreadMedia
	for _, media := range inboxread.MessageImage(m) {
		out = append(out, connectorwire.ThreadMedia(media))
	}
	return out
}
