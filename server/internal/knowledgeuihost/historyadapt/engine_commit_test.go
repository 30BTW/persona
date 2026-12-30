package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/history"
)

type interceptProgram struct {
	*pairProgram
	intercept func(*engineOp)
}

func (p interceptProgram) CallJSON(ctx context.Context, method, path string, data json.RawMessage, lang string, out any) (string, error) {
	kind, err := p.pairProgram.CallJSON(ctx, method, path, data, lang, out)
	if err == nil {
		raw := out.(*json.RawMessage)
		var op engineOp
		if json.Unmarshal(*raw, &op) == nil {
			p.intercept(&op)
			*raw, err = json.Marshal(op)
		}
	}
	return kind, err
}

func TestEngineBridgeCommit(t *testing.T) {
	for _, kind := range []string{"previous row", "other source", "wrong checkpoint", "fake omission", "cross chat", "after disable"} {
		t.Run(kind, func(t *testing.T) {
			p, h := directHistory(t, 33, "a")
			_, dispatch := New(h)
			var first string
			var seen bool
			program := interceptProgram{runProgram(t), func(op *engineOp) {
				if op.Op != "commit" {
					return
				}
				var q publication
				if err := unpack(op.Args, &q); err != nil {
					t.Fatal(err)
				}
				if len(q.Rows) == 0 {
					return
				}
				if first == "" {
					first = q.Rows[0].Ref
					return
				}
				if seen {
					return
				}
				seen = true
				switch kind {
				case "previous row":
					q.Rows[0].Ref = first
				case "other source":
					q.Source = "wrong"
				case "wrong checkpoint":
					q.Base = "expired"
				case "cross chat":
					q.Chat = "unknown"
				case "fake omission":
					q.Rows[0].Ref = ""
					q.Rows[0].GapAt = p.now
					q.Rows[0].Count = 900
				case "after disable":
					h.config.Enabled = false
				}
				op.Args, _ = json.Marshal(q)
			}}
			err := dispatch(t.Context(), program, nil)
			if !seen || (!errors.Is(err, errStep) && !errors.Is(err, history.ErrHistoryNotApproved)) {
				t.Fatalf("second commit was not refused: seen=%v err=%v", seen, err)
			}
			if st := p.state(t, "a"); st.Read != 10 || st.Written != 10 || st.Cursor == "" {
				t.Fatalf("first checkpoint changed: %+v", st)
			}
			if h.pages != 2 || h.notices != 0 {
				t.Fatalf("read=%d, notices=%d", h.pages, h.notices)
			}
		})
	}
}
