package extwire

func init() {
	addRouteScopes(map[string]string{
		"GET /api/v1/kb/recent": ScopeKBRead,
	})
}
