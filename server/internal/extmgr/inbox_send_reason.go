package extmgr

import (
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Why a reply of the inbox did not go out (#9125). A send that may have gone out is never one of these: it is
// assistant_in_doubt (sendInboxOnce). Each is a coded *rpc.Error whose message is a fixed English sentence: the
// connector's own words (a CLI's output, an extension's message, a thread id) stay out of it and go to the log as an
// allowlisted kind only (inboxSendLogKind).

// inboxSendRefusal is err, a reply's failure that is known not to have gone out, as the apps may be told it.
func inboxSendRefusal(err error) *rpc.Error { return inboxsend.Refusal(err, errCannotReply) }

// inboxSendError is the refusal code, with how long a rate limit lasts when it is known (seconds, rounded up).
func inboxSendError(code string, retryAfter float64) *rpc.Error {
	return inboxsend.SendError(code, retryAfter)
}

// inboxSendLogKind is what the log may say of a failed send's cause: lark-cli's own safe words (they never carry its
// output), else only the error's code and type. An extension's or a mail server's message can quote what was sent.
func inboxSendLogKind(err error) string {
	var cli *cliwire.Error
	var re *rpc.Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &cli) && cli != nil:
		return "lark-cli " + string(cli.Kind) + ": " + cli.Error()
	case errors.Is(err, errCannotReply), errors.Is(err, connector.ErrCannotReply):
		return err.Error() // fixed words, no identifiers
	case errors.Is(err, mailwire.ErrMaybeSent):
		return "mail: " + mailwire.ErrMaybeSent.Error() // its own fixed words, not what wraps them (the server's address)
	case errors.As(err, &re):
		return fmt.Sprintf("rpc code %q", re.Code)
	}
	return fmt.Sprintf("%T", err)
}
