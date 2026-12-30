package historyadapt

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestEngineBridgePrivacy(t *testing.T) {
	for _, tc := range []string{"deferred", "wire", "timeout", "stop"} {
		t.Run(tc, func(t *testing.T) {
			p, h := directHistory(t, 30, "private_chat")
			const private = "guard_private"
			h.hook = func(n int, q history.HistoryQuery, pg *history.HistoryPage) error {
				if n == 1 {
					for i := range pg.Messages {
						m := &pg.Messages[i]
						m.SenderID, m.SenderName, m.ID, m.Text = private+"user", private+"fullname", private+m.ID, private+"body"
					}
					pg.Older = private + "cursor"
					return nil
				}
				if q.Before != private+"cursor" {
					t.Fatalf("cursor not restored %q", q.Before)
				}
				switch tc {
				case "wire":
					return connectorFailure(private, false)
				case "timeout":
					return connectorFailure(private+"_timed_out", false)
				case "deferred":
					*pg = history.HistoryPage{Deferred: true, DeferredReason: private + "detail"}
				case "stop":
					*pg = history.HistoryPage{Pace: &history.Pace{Stop: true, Reason: private + "explanation"}}
				}
				return nil
			}
			prog := &smokeProgram{pairProgram: runProgram(t), forbidden: []string{private, "private_chat", "source0", "private-diagnostic", "Alice Example", "SECRET"}}
			_, dispatch := New(h)
			if err := dispatch(t.Context(), prog, nil); err != nil || h.pages != 2 {
				t.Fatalf("pages=%d err=%v", h.pages, err)
			}
			st := p.state(t, "private_chat")
			stop, ok := p.h.assets.ReadStop()
			switch tc {
			case "deferred":
				if ok || st.DeferredReason != private+"detail" || st.LastError != st.DeferredReason {
					t.Fatal("lost deferred reason", st, stop)
				}
				if err := dispatch(t.Context(), prog, nil); err != nil || h.pages != 2 {
					t.Fatalf("reopen pages=%d err=%v", h.pages, err)
				}
			case "stop":
				if !ok || stop.Text != private+"explanation" {
					t.Fatal("lost reason", stop)
				}
			default:
				if !ok || !strings.HasPrefix(stop.Args["code"], private) || (tc == "timeout") != (stop.Code == "call_timeout") {
					t.Fatal("source error", stop)
				}
			}
			t.Logf("requests=%d, peak=%d", prog.calls, prog.peak)
		})
	}
}
