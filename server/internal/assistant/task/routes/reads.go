// Package routes serves the Core Task Kernel's HTTP surface.
//
//persona:layer application
package routes

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Register installs the read routes at their Manager boundary. The roster uses
// the same setting when it advertises tasks_contracts_v1 to the Hub.
func Register(handle func(string, http.HandlerFunc), enabled func(context.Context) bool,
	list, revision, detail, timeline, rounds, image http.HandlerFunc,
) {
	for _, route := range []struct {
		pattern string
		read    http.HandlerFunc
	}{
		{assistantwire.RouteTaskList, list},
		{assistantwire.RouteTaskRevision, revision},
		{assistantwire.RouteTaskDetail, detail},
		{assistantwire.RouteTaskTimeline, timeline},
		{assistantwire.RouteTaskRounds, rounds},
		{assistantwire.RouteTaskImage, image},
	} {
		handle(route.pattern, WithKernel(enabled, route.read))
	}
}

// WithKernel applies the Manager's Task Kernel setting to a Core route.
func WithKernel(enabled func(context.Context) bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !enabled(r.Context()) {
			apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeTaskContractsUnavailable, i18n.Err("assistant-task_reads.contracts_unavailable"))
			return
		}
		next(w, r)
	}
}

// List writes the generated flat envelope and its page-specific validator.
func List(w http.ResponseWriter, r *http.Request, result assistantwire.TaskList, revision string) {
	raw, err := json.Marshal(result)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	writeTagged(w, r, raw, assistantwire.TaskListETag(raw), revision)
}

// Revision returns the manager's lightweight validator without reading a page.
func Revision(w http.ResponseWriter, r *http.Request, revision string) {
	raw, _ := json.Marshal(assistantwire.TaskRevision{Revision: revision})
	writeTagged(w, r, raw, revision, revision)
}

func writeTagged(w http.ResponseWriter, r *http.Request, raw []byte, tag, revision string) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Type", "application/json")
	h.Set("ETag", tag)
	if revision != "" {
		h.Set(assistantwire.TaskRevisionHeader, revision)
	}
	if assistantwire.WeakETagMatches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(raw)
}
