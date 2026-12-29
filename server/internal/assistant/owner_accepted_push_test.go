package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs/briefstest"
	"testing"
	"time"
)

func TestOwnerAcceptedPush(t *testing.T) {
	owner := func(text string) *briefs.BriefRequest { return &briefs.BriefRequest{Text: text, At: time.Now().UTC()} }
	for _, tc := range []struct {
		name, by        string
		req             *briefs.BriefRequest
		userCheck, held bool
		want            int
	}{
		{"owner asked", briefs.ByOwner, owner("Fix the login crash"), false, false, 1},
		{"held", briefs.ByOwner, owner("Fix the login crash"), false, true, 1},
		{"outside supervision", briefs.ByOwner, owner("<外部督办> 请汇报进度"), false, false, 0},
		{"assistant started", briefs.ByAssistant, nil, false, false, 0},
		{"user check", briefs.ByOwner, owner("Fix the login crash"), true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, _, _ := conclusionService(t, true)
			pushQuietFor(t, s, false)
			f.mu.Lock()
			f.notifyResult = NotifyResult{OK: true, Held: tc.held}
			f.mu.Unlock()
			briefstest.ReplaceRecord(t, &s.tbriefs, s, todo.ID, func(rec *briefs.BriefRecord) {
				rec.StartedBy, rec.Request = tc.by, tc.req
			})
			reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "note": "Merged\nDetails", "user_check": tc.userCheck})
			count := 0
			for _, n := range f.pushed() {
				if n.Title == todo.Title {
					count++
					if n.Asked || n.RelatedKey != "owner-accepted:"+todo.ID || n.Body != "Merged" || n.SessionID != "conv1" {
						t.Fatalf("unexpected push: %+v", n)
					}
				}
			}
			if count != tc.want {
				t.Fatalf("acceptance pushes = %d, want %d", count, tc.want)
			}
			if a := askOf(s, todo.ID); tc.held && (a == nil || !a.Conclusion || !a.NoCard) {
				t.Fatalf("held conclusion must be cardless: %+v", a)
			}
		})
	}
}
