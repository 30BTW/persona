package book

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestTodoDepthRoundTrip(t *testing.T) {
	row := db.TodoRow{}
	for _, value := range []string{"", "quick", "deep", ""} {
		(db.TodoEdit{Depth: &value}).Apply(&row, time.Time{})
		var task Todo
		task.SetPlan(row)
		var saved db.TodoRow
		task.KeepPlan(&saved)
		(db.TodoEdit{}).Apply(&saved, time.Time{})
		if saved.Depth != value {
			t.Fatalf("depth %q became %q", value, saved.Depth)
		}
	}
}
