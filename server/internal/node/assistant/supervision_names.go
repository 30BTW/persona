package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// SupervisionNamesArgs names the launchers that can run supervision, for the refusal of one that cannot.
func SupervisionNamesArgs(lang i18n.Lang, names []string) i18n.Args {
	label := strings.Join(names, ", ")
	if label == "" {
		label = i18n.T(lang, "rpc-errors.assistant_supervision_none")
	}
	return i18n.Args{"launchers": label}
}
