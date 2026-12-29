package integration_test

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQuietNeedsCards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		gather time.Duration
	}{
		{"same second after delivery", 50 * time.Millisecond},
		{"one gathering across agents", 15 * time.Second},
		{"withdrawn during gathering", 15 * time.Second},
		{"withdrawn while queued", 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				defer assistant.SetSuperviseTimings(tc.gather, tc.gather, tc.gather)()
				now := time.Now()
				st := newSetupTestStore()
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "main", "auto_supervision_mode": "all", "agent_cards_to_owner": true})
				st.todos = []db.TodoRow{{ID: "task", Title: "Choose a branch", Origin: "main", Quiet: true, CreatedAt: now, UpdatedAt: now}}
				st.supervision = []db.TodoSupervisionRow{{TodoID: "task", Supervisor: "main", UpdatedAt: now}}
				hub := &backlogHub{sessions: []proto.Session{{MachineID: "server", SessionID: "main", Assistant: true, Status: proto.StatusIdle}}}
				for _, sid := range []string{"first", "second"} {
					st.agents = append(st.agents, db.TodoAgentRow{TodoID: "task", MachineID: "server", SessionID: sid, LinkedAt: now})
					hub.sessions = append(hub.sessions, proto.Session{MachineID: "server", SessionID: sid, Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1, UpdatedAt: now})
				}
				queued := tc.name == "withdrawn while queued"
				if queued {
					hub.sessions[0].Status = proto.StatusWorking
				}
				s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }})
				defer s.Close()
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				raise := func(id, sid, question string) context.CancelFunc {
					ix := proto.Interaction{ID: id, MachineID: "server", SessionID: sid, Kind: proto.IxQuestion, Agent: "codex", ToolName: "request_user_input", Questions: []proto.Question{{Question: question}}, CreatedAt: time.Now(), ExpiresAt: now.Add(time.Hour)}
					c, cancel := context.WithCancel(ctx)
					go func() {
						_, err := s.AskCard(c, ix)
						if c.Err() == nil {
							t.Errorf("unexpected early completion for %s: %v", id, err)
						}
					}()
					synctest.Wait()
					s.InteractionRaised(ctx, assistant.InteractionRaised{Interaction: ix})
					synctest.Wait()
					return cancel
				}
				flush := func() []recordedSend {
					<-time.After(tc.gather + time.Millisecond)
					synctest.Wait()
					return hub.snapshotSends()
				}
				first := raise("card-a", "first", "Choose A?")
				if tc.gather < time.Second {
					if sent := flush(); len(sent) != 1 || !strings.Contains(sent[0].Text, "Choose A?") {
						t.Fatalf("first delivery: %+v", sent)
					}
					first()
					synctest.Wait()
					raise("card-b", "first", "Choose A?")
					if sent := flush(); time.Now().Unix() != now.Unix() || len(sent) != 2 || !strings.Contains(sent[1].Text, "Choose A?") {
						t.Fatalf("same-second deliveries: %+v", sent)
					}
					return
				}
				raise("card-b", "first", "Choose B?")
				last := raise("card-c", "second", "Choose C?")
				if tc.name == "withdrawn during gathering" {
					last()
					synctest.Wait()
				}
				if sent := hub.snapshotSends(); len(sent) != 0 {
					t.Fatalf("sent during gather: %+v", sent)
				}
				sent := flush()
				if queued {
					if len(sent) != 0 || queueLenFor(st.backlogStore, "main") != 1 {
						t.Fatal("notice did not queue behind the busy supervisor")
					}
					last()
					synctest.Wait()
					hub.sessions[0].Status = proto.StatusIdle
					s.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
					sent = hub.snapshotSends()
				}
				if len(sent) != 1 {
					t.Fatalf("deliveries: %+v", sent)
				}
				text := sent[0].Text
				for _, q := range []string{"Choose A?", "Choose B?", "Choose C?"} {
					want := 1
					if tc.name != "one gathering across agents" && q == "Choose C?" {
						want = 0
					}
					if strings.Count(text, q) != want {
						t.Fatalf("want %d occurrences of %q in %s", want, q, text)
					}
				}
				for _, line := range strings.Split(text, "\n") {
					if strings.Count(line, "Choose ") > 1 {
						t.Fatalf("cards share a line: %s", line)
					}
				}
			})
		})
	}
}
