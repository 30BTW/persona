package managedworkspace

import (
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// RegisterNamingRoutes mounts workspace naming and plan routes on handle.
func (c Component) RegisterNamingRoutes(handle func(string, http.HandlerFunc), readBody func(http.ResponseWriter, *http.Request, any) bool,
	readIntent func(http.ResponseWriter, *http.Request) (NamingRequest, bool), writeError func(http.ResponseWriter, error)) {
	handle("GET /api/v1/todos/{id}/workspace-rules", func(w http.ResponseWriter, r *http.Request) {
		st, ok := c.host.Store().(PlanStore)
		if !ok {
			writeError(w, repositorywire.Problem("store_unavailable"))
			return
		}
		record, err := st.TodoWorkspaceRules(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, record)
	})
	handle("PUT /api/v1/todos/{id}/workspace-rules", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ExpectedRevision *int64          `json:"expected_revision"`
			Rules            json.RawMessage `json:"workspace_rules"`
		}
		if !readBody(w, r, &in) {
			return
		}
		if !repositorywire.ValidRevision(in.ExpectedRevision) || len(in.Rules) == 0 {
			writeError(w, repositorywire.Problem("invalid"))
			return
		}
		st, ok := c.host.Store().(PlanStore)
		if !ok {
			writeError(w, repositorywire.Problem("store_unavailable"))
			return
		}
		record, err := st.SetTodoWorkspaceRules(r.Context(), r.PathValue("id"), *in.ExpectedRevision, in.Rules)
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, record)
	})
	for _, sample := range []bool{false, true} {
		pattern := "POST /api/v1/todos/{id}/workspace-naming/preview"
		if sample {
			pattern = "POST /api/v1/assistant/workspace-naming/preview"
		}
		handle(pattern, func(w http.ResponseWriter, r *http.Request) {
			intent, ok := readIntent(w, r)
			if !ok {
				return
			}
			preview, _, err := c.PreviewNaming(r.Context(), r.PathValue("id"), intent, sample)
			if err != nil {
				writeError(w, err)
				return
			}
			apierr.WriteJSON(w, preview)
		})
	}
	handle("GET /api/v1/todos/{id}/workspace-naming/plans/{operation_id}", func(w http.ResponseWriter, r *http.Request) {
		st, ok := c.host.Store().(PlanStore)
		if !ok {
			writeError(w, repositorywire.Problem("store_unavailable"))
			return
		}
		p, err := st.WorkspaceNamingPlan(r.Context(), r.PathValue("id"), r.PathValue("operation_id"))
		if err != nil {
			writeError(w, err)
			return
		}
		if p == nil {
			writeError(w, db.ErrTodoNotFound)
			return
		}
		apierr.WriteJSON(w, p)
	})
	handle("POST /api/v1/todos/{id}/workspace-naming/plans", func(w http.ResponseWriter, r *http.Request) {
		intent, ok := readIntent(w, r)
		if !ok {
			return
		}
		preview, err := c.SaveNamingPlan(r.Context(), r.PathValue("id"), intent)
		if err != nil {
			writeError(w, err)
			return
		}
		if preview.Plan != nil {
			apierr.WriteJSON(w, preview.Plan)
			return
		}
		apierr.WriteJSON(w, preview)
	})
}

// RegisterRoutes connects the existing Core workspace endpoints to their lifecycle component.
func (c Component) RegisterRoutes(handle func(string, http.HandlerFunc), readBody func(http.ResponseWriter, *http.Request, any) bool,
	readIntent func(http.ResponseWriter, *http.Request) (NamingRequest, bool), writeError func(http.ResponseWriter, error), mirrors storageMirrors) {
	c.registerStorageRoutes(handle, mirrors)
	handle("GET /api/v1/todos/{id}/backend-workspace", func(w http.ResponseWriter, r *http.Request) {
		record, err := c.TaskWorkspace(r.Context(), r.PathValue("id"), "")
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"workspace": record})
	})
	handle("GET /api/v1/todos/{id}/backend-workspace/operations/{operation_id}", func(w http.ResponseWriter, r *http.Request) {
		view, err := c.Inspect(r.Context(), r.PathValue("id"), r.PathValue("operation_id"))
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, view)
	})
	handle(assistantwire.RouteBackendWorkspacePrepare, func(w http.ResponseWriter, r *http.Request) {
		intent, ok := readIntent(w, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		record, err := c.PrepareIntent(r.Context(), id, intent)
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, record)
	})
	for _, action := range []string{"cancel", "cleanup"} {
		handle("POST /api/v1/todos/{id}/backend-workspace/"+action, func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				OperationID  string `json:"operation_id"`
				Force        bool   `json:"force,omitempty"`
				DeleteBranch bool   `json:"delete_branch,omitempty"`
			}
			if !readBody(w, r, &in) {
				return
			}
			if !workspacenaming.ValidOperationID(in.OperationID) {
				writeError(w, taskworkspace.Failure("invalid_input", action, in.OperationID, "", ""))
				return
			}
			var record *taskworkspace.Record
			var err error
			if action == "cancel" {
				record, err = c.Cancel(r.Context(), r.PathValue("id"), in.OperationID)
			} else {
				record, err = c.Cleanup(r.Context(), r.PathValue("id"), in.OperationID, in.Force, in.DeleteBranch)
			}
			if err != nil {
				writeError(w, err)
				return
			}
			apierr.WriteJSON(w, record)
		})
	}
}
