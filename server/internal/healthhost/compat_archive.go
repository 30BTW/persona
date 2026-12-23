package healthhost

import "net/http"

func archiveCompatRoutes() []compatRoute {
	return []compatRoute{
		{method: http.MethodPost, path: compatHealthPrefix + "/archive/batches", access: compatFull},
		{method: http.MethodGet, path: compatHealthPrefix + "/archive/batches/", prefix: true, access: compatArchiveRead},
		{method: http.MethodGet, path: compatHealthPrefix + "/archive/changes", access: compatArchiveRead, query: []string{"after", "limit", "types"}},
		{method: http.MethodGet, path: compatHealthPrefix + "/archive/samples", access: compatArchiveRead, query: []string{"type", "start", "end", "include_deleted", "cursor", "after", "limit"}},
		{method: http.MethodGet, path: compatHealthPrefix + "/archive/status", access: compatArchiveRead},
		{method: http.MethodGet, path: compatHealthPrefix + "/archive/settings", access: compatArchiveRead},
		{method: http.MethodPut, path: compatHealthPrefix + "/archive/settings", access: compatFull},
	}
}
