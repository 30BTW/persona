package sandboxmedia

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubLocalFileConn struct {
	args []string
}

func (stubLocalFileConn) ID() string   { return "stub" }
func (stubLocalFileConn) Name() string { return "Stub" }
func (c stubLocalFileConn) Manifest() connector.Manifest {
	return connector.Manifest{LocalFileArgs: c.args}
}
func (stubLocalFileConn) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}

type stubOwner struct{ conn connector.Connector }

func (o stubOwner) Owner(string) connector.Connector { return o.conn }

var _ connector.Connector = stubLocalFileConn{}
var _ proto.Tool

func TestHasLocalFiles(t *testing.T) {
	owner := stubOwner{conn: stubLocalFileConn{args: []string{"image", "file"}}}
	for _, tc := range []struct {
		name  string
		owner Owner
		args  string
		want  bool
	}{
		{"nil_owner", nil, `{"file":"/tmp/a.pdf"}`, false},
		{"no_declared_args", stubOwner{conn: stubLocalFileConn{}}, `{"file":"/tmp/a.pdf"}`, false},
		{"text_only", owner, `{"text":"hello"}`, false},
		{"blank_file_value", owner, `{"file":"   "}`, false},
		{"empty_array_value", owner, `{"file":[]}`, false},
		{"single_file_path", owner, `{"file":"/tmp/a.pdf"}`, true},
		{"case_folded_image_key", owner, `{"Image":"/tmp/a.png"}`, true},
		{"non_empty_array", owner, `{"file":["/tmp/a.pdf"]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasLocalFiles(tc.owner, "stub_send", json.RawMessage(tc.args)); got != tc.want {
				t.Fatalf("HasLocalFiles(%s) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}
