package pushgrade

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A notify_user call is read as the hub reads it: a title or body is required, and a level is P0, P1 or left for the
// hub, never normalized here.
func TestParseArgs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    string
		want    Args
		wantErr string
	}{
		{"no level keeps the hub's decision", `{"title":"Report","body":"Ready"}`,
			Args{Title: "Report", Body: "Ready"}, ""},
		{"P0", `{"title":"Report","body":"Ready","push_level":"P0"}`,
			Args{Title: "Report", Body: "Ready", PushLevel: assistantwire.LevelP0}, ""},
		{"P1 with a quote and a key", `{"title":"T","body":"B","push_level":"P1","owner_quote":"do it","related_key":"pr-1"}`,
			Args{Title: "T", Body: "B", PushLevel: assistantwire.LevelP1, OwnerQuote: "do it", RelatedKey: "pr-1"}, ""},
		{"no title and no body", `{"push_level":"P0"}`, Args{PushLevel: "P0"}, "title and body are required"},
		{"blank title and body", `{"title":"   ","body":"\t"}`, Args{Title: "   ", Body: "\t"}, "title and body are required"},
		{"a level that is not P0 or P1", `{"title":"T","body":"B","push_level":"P2"}`, Args{Title: "T", Body: "B", PushLevel: "P2"},
			"push_level must be P0 or P1"},
		{"a level in another case", `{"title":"T","body":"B","push_level":"p0"}`, Args{Title: "T", Body: "B", PushLevel: "p0"},
			"push_level must be P0 or P1"},
		{"not an object", `["title","body"]`, Args{}, "title and body are required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseArgs(json.RawMessage(tc.args))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("args = %+v, want %+v", got, tc.want)
			}
		})
	}
}
