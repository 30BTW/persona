package channelpace

import (
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CallError is what the manager is told of a call that was not taken: refused for good when it came from no owner, else
// worth another try.
func CallError(err error) error {
	if errors.Is(err, capabilitywire.ErrNotOwner) {
		return &rpc.Error{Code: assistantwire.CodeNotChannelOwner, Message: err.Error()}
	}
	return &rpc.Error{Code: assistantwire.CodeTryAgain, Message: err.Error()}
}
