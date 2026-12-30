package lifecycleapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestServeTaskMark(t *testing.T) {
	newReq := func(role, id string) *http.Request {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/tasks/"+id+"/someday", nil)
		req.Pattern = assistantwire.RouteTaskClearSomeday
		if role != "" {
			req.Header.Set(assistantwire.RoleHeader, role)
		}
		req.SetPathValue("id", id)
		return req
	}
	run := func(t *testing.T, allowed bool, isTask bool, err error) (*httptest.ResponseRecorder, bool) {
		t.Helper()
		marked := false
		fn := lifecycleapi.ServeTaskMark(
			func(w http.ResponseWriter, _ *http.Request) bool {
				if !allowed {
					w.WriteHeader(http.StatusForbidden) // MarkAllowed writes the real refusal
				}
				return allowed
			},
			func(string) bool { return isTask },
			func(_ context.Context, id string) (assistantwire.TaskWritten, error) {
				marked = true
				if err != nil {
					return assistantwire.TaskWritten{}, err
				}
				return assistantwire.TaskWritten{ID: assistantwire.TaskID(id)}, nil
			})
		rec := httptest.NewRecorder()
		fn(rec, newReq("full", "t1"))
		return rec, marked
	}

	t.Run("answer role refused before lookup", func(t *testing.T) {
		rec, marked := run(t, false, true, nil)
		if rec.Code != http.StatusForbidden || marked {
			t.Fatalf("code=%d marked=%v body=%s", rec.Code, marked, rec.Body.String())
		}
	})

	t.Run("personal row or unknown id is task not found", func(t *testing.T) {
		rec, marked := run(t, true, false, nil)
		if rec.Code != http.StatusNotFound || marked {
			t.Fatalf("code=%d marked=%v body=%s", rec.Code, marked, rec.Body.String())
		}
		var body struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code != assistantwire.CodeTaskNotFound {
			t.Fatalf("code=%q err=%v body=%s", body.Code, err, rec.Body.String())
		}
	})

	t.Run("missing row after lookup is task not found", func(t *testing.T) {
		rec, marked := run(t, true, true, db.ErrTodoNotFound)
		if rec.Code != http.StatusNotFound || !marked {
			t.Fatalf("code=%d marked=%v body=%s", rec.Code, marked, rec.Body.String())
		}
	})

	t.Run("other errors are 500", func(t *testing.T) {
		rec, _ := run(t, true, true, errors.New("boom"))
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "boom") {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("success answers the Task write receipt", func(t *testing.T) {
		rec, marked := run(t, true, true, nil)
		if rec.Code != http.StatusOK || !marked {
			t.Fatalf("code=%d marked=%v body=%s", rec.Code, marked, rec.Body.String())
		}
		var reply assistantwire.TaskWriteReply
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply.Task.ID != "t1" {
			t.Fatalf("reply=%+v err=%v body=%s", reply, err, rec.Body.String())
		}
	})
}
