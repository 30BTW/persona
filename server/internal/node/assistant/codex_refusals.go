package assistant

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexPermissionUnavailable refuses a permission change a Codex conversation cannot take now.
func CodexPermissionUnavailable(ctx context.Context) error {
	return Refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"), "")
}

// CodexSettingsUnknown says a settings change was sent and Codex did not confirm it.
func CodexSettingsUnknown(ctx context.Context) error {
	return Refusal(proto.CodeModesCodexUnconfirmed, i18n.T(i18n.From(ctx), "rpc-errors.modes_partial_failed"), "")
}

// ExternalRefusal is an external adapter's refusal in the caller's language.
func ExternalRefusal(ctx context.Context, code string) error {
	return Refusal(code, i18n.T(i18n.From(ctx), "external-adapter."+strings.TrimPrefix(code, "adapter_")), "")
}
