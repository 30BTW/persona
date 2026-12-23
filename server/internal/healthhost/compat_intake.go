package healthhost

import "net/http"

const compatHealthPrefix = "/api/v1/assistant/health"

func intakeCompatRoutes() []compatRoute {
	return []compatRoute{
		{method: http.MethodGet, path: compatHealthPrefix + "/items", access: compatFull},
		{method: http.MethodPut, path: compatHealthPrefix + "/items", access: compatFull},
		{method: http.MethodGet, path: compatHealthPrefix + "/intake", access: compatIntakeRead, query: []string{"days"}},
		{method: http.MethodPost, path: compatHealthPrefix + "/intake", access: compatIntakePost},
		{method: http.MethodDelete, path: compatHealthPrefix + "/intake/", prefix: true, access: compatFull},
		{method: http.MethodGet, path: compatHealthPrefix + "/intake/changes", access: compatFull, query: []string{"after", "limit"}},
		{method: http.MethodPost, path: compatHealthPrefix + "/intake/ui", access: compatFull},
		{method: http.MethodPost, path: compatHealthPrefix + "/intake/import", access: compatFull},
		{method: http.MethodPost, path: compatHealthPrefix + "/water/reminder", access: compatFull},
		{method: http.MethodPost, path: compatHealthPrefix + "/tell", access: compatTell},
	}
}
