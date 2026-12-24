package larkxdm

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// startRefusalKey is the text for the visitor whose start or message was refused with code ("" none: not a refusal, so
// it may pass by itself). The refusal's own message is the owner's: it may name computers, launchers and sessions.
func startRefusalKey(code string) string {
	switch code {
	case proto.CodeNodeOutdated:
		return "assistant-feishu.larkx_dm_start_refused_outdated"
	case codeVisitorUnsupported, proto.CodeLauncherIncompatible, proto.CodeLauncherKindMissing,
		proto.CodeLauncherOutOfScope, proto.CodeLauncherOwnService:
		return "assistant-feishu.larkx_dm_start_refused_launcher"
	case ErrOwnershipUnavailable.Code:
		return "assistant-feishu.larkx_dm_start_refused_records"
	case codeVisitorUnconfirmed, "visitor_session_mismatch":
		return "assistant-feishu.larkx_dm_start_refused"
	}
	return ""
}

// launcherRefusals are the messages, which carry no code, that say the launcher set for visitors cannot run their
// conversation on that computer.
var launcherRefusals = []string{"assistant-start.launcher_no_substitute", "assistant-start.launcher_not_main_chat",
	"assistant-start.launcher_not_main_chat_instead", "external-adapter.scope_required", "external-adapter.purpose_unsupported",
	"assistant-models.err_not_launcher", "assistant-models.err_api_as_launcher"}

// refusalCode is the code err was refused with, also when no launcher for visitors can run ("" none).
func refusalCode(err error) string {
	var re *rpc.Error
	var m *i18n.Message
	if errors.As(err, &m) && slices.Contains(launcherRefusals, m.Key) {
		return codeVisitorUnsupported
	} else if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// tellRefusal is err, why turn's session did not start or take the message, as the channel's extension is answered: a
// refusal as the text to show the visitor (CodeGuestStartRefused), with what it says itself kept to the log and the
// audit. Another error stays as it is, and so does a shadow turn's, of which the visitor sees nothing. One that comes
// with CodeGuestStartRefused of its own loses it: the extension shows that code's text, so only this func may give it.
func tellRefusal(ctx context.Context, h Host, turn assistantwire.LarkxDMGuestTurn, session string, err error) error {
	code := refusalCode(err)
	key := startRefusalKey(code)
	if code == assistantwire.CodeGuestStartRefused {
		return errors.New(err.Error())
	} else if key == "" {
		return err
	}
	h.Audit(ctx, "failed", code, turn, session)
	h.Logf("larkx dm: visitor turn %s refused (%s): %v", turn.RequestID, code, err)
	if turn.Mode == "shadow" {
		return err
	}
	// The first *rpc.Error is what is sent on; err stays for this process alone.
	return fmt.Errorf("%w: %w", &rpc.Error{Code: assistantwire.CodeGuestStartRefused,
		Message: i18n.T(noticeLangFromQuestion(turn.Question, h.Lang(ctx)), key)}, err)
}

// RecordsUnavailable is err, a book that says whose a session is that could not be read or written, as a refusal (nil: none).
func RecordsUnavailable(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrOwnershipUnavailable, err)
}

// GuestUnbound is why a guest's session answered under another id was not taken as theirs: err, its record that could
// not be written, or none (nil: the node named no session that may be). A private chat's (dm) is told as a refusal.
func GuestUnbound(dm string, err error) error {
	const text = "the node did not start the guest under its registered session id"
	switch {
	case dm == "":
		return cmp.Or(err, errors.New(text))
	case err == nil:
		return unconfirmed(text)
	}
	return RecordsUnavailable(err)
}
