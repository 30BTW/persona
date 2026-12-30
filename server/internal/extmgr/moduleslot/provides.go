package moduleslot

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

// ProvidesModule reports whether the complete manifest declares every
// contribution the host names for module m, including the HTTP runtime when
// the host entry requires it. The host owns the module list; a package never
// names the module it claims.
func ProvidesModule(m modapi.ExtensionModule, full *extension.Manifest) bool {
	if m.RequiresHTTP && (full.Runtime == nil || !full.Runtime.HTTP) {
		return false
	}
	for _, required := range m.Contributions {
		point, id, _ := strings.Cut(required, "/")
		if !slices.Contains(full.Items(point), id) {
			return false
		}
	}
	return true
}
