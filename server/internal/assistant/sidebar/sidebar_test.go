package sidebar_test

import (
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func chat(id string) proto.Session { return proto.Session{SessionID: id, Assistant: true} }

func TestCount(t *testing.T) {
	main := chat("main")
	archived, deleted, health, aside, other, agent := chat("archived"), chat("deleted"), chat("health"), chat("aside"), chat("other"), chat("agent")
	archived.Archived = true
	deleted.SetDeleted(true)
	health.Space, aside.Origin, other.Manager, agent.Assistant = "health", "aside", "other", false
	rows := []proto.Session{main, main, chat("ordinary"), archived, deleted, health, aside, other, agent}
	if got := sidebar.Count(rows, "manager").UnarchivedChatCount; got != 2 {
		t.Fatalf("count = %d, want main and ordinary only", got)
	}
}

func TestCountPtr(t *testing.T) {
	for _, rows := range [][]proto.Session{nil, {chat("main")}} {
		got := sidebar.CountPtr(rows, "manager")
		if got == nil || *got != sidebar.Count(rows, "manager") {
			t.Fatalf("count pointer for %d rows: %+v", len(rows), got)
		}
		b, err := json.Marshal(got)
		if len(rows) == 0 && (err != nil || string(b) != `{"unarchived_chat_count":0}`) {
			t.Fatalf("zero: %s, %v", b, err)
		}
	}
}

func TestAppendKeepsScopeAndHistory(t *testing.T) {
	archived, deleted := chat("archived"), chat("deleted")
	archived.Archived = true
	deleted.SetDeleted(true)
	rows := []proto.Session{chat("main"), archived, deleted, chat("health"), chat("unknown")}
	scope := func(c proto.Session) (string, bool) {
		if c.SessionID == "health" {
			return "health", true
		}
		return "", c.SessionID != "unknown"
	}
	for _, history := range []bool{false, true} {
		got := sidebar.Append(nil, rows, "machine", "", history, scope)
		want := 1
		if history {
			want = 2
		}
		if len(got) != want || got[0].MachineID != "machine" || sidebar.Count(got, "manager").UnarchivedChatCount != 1 {
			t.Fatalf("history %v: %+v", history, got)
		}
	}
	if got := sidebar.Append(nil, rows, "machine", "health", false, scope); len(got) != 1 || got[0].Space != "health" {
		t.Fatalf("health scope: %+v", got)
	}
}

func TestPublisherLifecycleAndExplicitZero(t *testing.T) {
	var p sidebar.Publisher
	rows := []proto.Session{}
	var counts []int
	publish := func() {
		p.Publish("manager", func() []proto.Session { return rows }, func(e assistantwire.SidebarEvent) {
			if e.Type != "assistant_settings" || e.Manager != "manager" {
				t.Fatalf("event: %+v", e)
			}
			counts = append(counts, e.Sidebar.UnarchivedChatCount)
			if e.Sidebar.UnarchivedChatCount == 0 {
				b, err := json.Marshal(e.Sidebar)
				if err != nil || string(b) != `{"unarchived_chat_count":0}` {
					t.Fatalf("zero: %s, %v", b, err)
				}
			}
		})
	}
	publish()
	rows = append(rows, chat("main"))
	publish()
	rows = append(rows, chat("new"))
	publish()
	rows[1].Archived = true
	publish()
	rows[1].Archived = false
	publish()
	rows[1].SetDeleted(true)
	publish()
	publish() // unchanged: no redundant event
	rows[0].SetDeleted(true)
	publish()
	p.Reset()
	publish() // reconnect repeats the current total, even when unchanged
	if want := []int{0, 1, 2, 1, 2, 1, 0, 0}; !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts %v, want %v", counts, want)
	}
}

func TestPublisherSerializesReadThroughDelivery(t *testing.T) {
	var p sidebar.Publisher
	entered, release := make(chan struct{}), make(chan struct{})
	var counts []int
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		p.Publish("manager", func() []proto.Session { close(entered); <-release; return []proto.Session{chat("a")} }, func(e assistantwire.SidebarEvent) { counts = append(counts, e.Sidebar.UnarchivedChatCount) })
	}()
	<-entered
	go func() {
		defer wg.Done()
		p.Publish("manager", func() []proto.Session { return []proto.Session{} }, func(e assistantwire.SidebarEvent) { counts = append(counts, e.Sidebar.UnarchivedChatCount) })
	}()
	close(release)
	wg.Wait()
	if !reflect.DeepEqual(counts, []int{1, 0}) {
		t.Fatalf("counts %v", counts)
	}
}
