package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// kb_get on a meeting's recording prints its minutes, where each action item stands now, its photos and its transcript,
// in that order: the assistant answers "what is still open from that meeting" from it.
func TestKBGetSaysWhereTheActionItemsStand(t *testing.T) {
	const id = "66666666-6666-4666-8666-666666666666"
	dir := t.TempDir()
	store, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	putRoomMeeting(t, store, id, nil, func(r *recordingwire.Recording) {
		r.Complete, r.MinutesState, r.Chars = true, kb.MinutesReady, 17
	})
	at := filepath.Join(store.Dir, kb.KindRecording, id)
	minutes := recordingwire.Minutes{Version: 1, Title: "Design review", Markdown: "# Design review\n", Actions: []recordingwire.MinutesAction{
		{ID: "a1", Who: "Bo", What: "Add the test", By: "Friday", DueDate: "2026-12-04", TodoID: "todo_open"},
		{ID: "a2", What: "Fix the export", TodoID: "todo_done"},
		{ID: "a3", What: "Mail the notes", TodoID: "todo_gone"},
		{ID: "a4", What: "Book the room", TodoID: "todo_cancelled"},
		{ID: "a5", What: "Draft the plan"},
	}}
	raw, err := json.Marshal(minutes)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"minutes.json": string(raw), "transcript.md": "We keep the cap.\n",
		"segments.json": `[{"start":0,"end":9,"text":"We keep the cap."}]`,
		"photos.json":   `{"next":2,"rev":1,"photos":[{"n":1,"id":"p","at":5,"mime":"image/jpeg","caption":"Whiteboard","text":"Q3 budget"}]}`,
		"photos.md":     "[P1] photo: Whiteboard · Q3 budget\n",
	} {
		if err := os.WriteFile(filepath.Join(at, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	own, done, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	st, err := db.Open(t.Context(), own, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "m1", Main: "main"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []db.TodoRow{
		{ID: "todo_open", Title: "Bo: Add the test for exports"},
		{ID: "todo_done", Title: "Fix the export", DoneAt: &now},
		{ID: "todo_cancelled", Title: "Book the room", DoneAt: &now, DoneBy: db.DoneByCancelled},
	} {
		row.CreatedAt, row.UpdatedAt = now, now
		if err := st.CreateTodo(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	hub := &roomNode{roomHub: roomHub{deleted: make(chan string, 8)}, calls: map[string][]map[string]any{}}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st },
		KB: &knowledge.Options{Dir: dir}, Modules: []modapi.Module{}, Logf: t.Logf})
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := assistant.NewBusHub(assistant.BusOptions{}).Serve(ctx, svc); !errors.Is(err, context.Canceled) {
			t.Errorf("stop the assistant: Serve = %v, want context.Canceled", err)
		}
	})
	res := svc.Tool(t.Context(), w.ToolCall{MachineID: "m1", SessionID: "main", Name: "kb_get",
		Arguments: json.RawMessage(`{"kind":"recordings","id":"` + id + `"}`)})
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("%+v", res)
	}
	got, from := res.Content[0].Text, 0
	for _, want := range []string{
		"\nminutes.md:\n# Design review",
		"\nAction items as they stand",
		`- a1 Bo: Add the test (by Friday, 2026-12-04) → to-do todo_open "Bo: Add the test for exports" open`,
		"- a2 Fix the export → to-do todo_done done 2026-12-02",
		"- a3 Mail the notes → its to-do todo_gone was deleted",
		"- a4 Book the room → to-do todo_cancelled cancelled",
		"- a5 Draft the plan → suggested only, not a to-do",
		"\nphotos.md:\n[P1] ",
		"\ntranscript.md:\n",
	} {
		i := strings.Index(got[from:], want)
		if i < 0 {
			t.Fatalf("no %q after what comes before it in\n%s", want, got)
		}
		from += i
	}
}
