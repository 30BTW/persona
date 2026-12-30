package devicewire

// Cross-machine link routing configuration (internal/devices link_routing.go). The owner-wide config is stored by the
// devices manager under the link_routing.v1 settings key and relayed by the hub; the machine-scoped browser discovery and
// native open routes are answered by the hub itself and call the node (see hub/link_routing.go).

const (
	// LinkRoutingConfigGetRoute reads the owner's link routing config.
	LinkRoutingConfigGetRoute = "GET /api/v1/link-routing/config"
	// LinkRoutingConfigPutRoute replaces the config with an optimistic revision check.
	LinkRoutingConfigPutRoute = "PUT /api/v1/link-routing/config"

	// MachineBrowsersRoute lists the browsers and profiles discovered on one machine's node.
	MachineBrowsersRoute = "GET /api/v1/machines/{mid}/browsers"
	// MachineOpenURLRoute asks one machine's node to open a URL natively.
	MachineOpenURLRoute = "POST /api/v1/machines/{mid}/open-url"
)

func init() {
	// Only the manager-owned config routes are relayed to the devices manager. The machine routes are hub routes.
	Routes = append(Routes, LinkRoutingConfigGetRoute, LinkRoutingConfigPutRoute)
}
