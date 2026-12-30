package sessionexec

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestResumeStartsSettle(t *testing.T) {
	var r RecentStarts
	at := time.Date(2026, 11, 23, 14, 0, 0, 0, time.UTC)
	r.BeginResume("uncertain", at)(errors.New("no answer"))
	if !r.Settling("uncertain", at.Add(ResumeSettle-time.Second)) || r.Settling("uncertain", at.Add(ResumeSettle)) {
		t.Fatal("an uncertain resume did not settle after ResumeSettle")
	}
	r.BeginResume("ran", at)(nil)
	if !r.Settling("ran", at.Add(time.Second)) {
		t.Fatal("a resume that returned held nothing off until its Agent was seen")
	}
	r.Seen("ran")
	if r.Settling("ran", at.Add(time.Second)) {
		t.Fatal("an Agent seen running still held the next resume off")
	}
	refused := &rpc.Error{Code: "start_refused", Data: json.RawMessage(`{"delivered":"none"}`)}
	r.BeginResume("refused", at)(refused)
	if r.Settling("refused", at.Add(time.Second)) {
		t.Fatal("a start that ran nothing held the next resume off")
	}
}
