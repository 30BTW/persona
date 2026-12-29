package extwire

func init() {
	addRouteScopes(map[string]string{
		"GET /api/v1/sessions/hidden":              ScopeAgentsRead,
		"POST /api/v1/sessions/{mid}/{sid}/hide":   ScopeAgentsControl,
		"POST /api/v1/sessions/{mid}/{sid}/unhide": ScopeAgentsControl,
	})
}
