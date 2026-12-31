package fileops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
)

// TestWorkspaceRPCDispatch pins the nodeRPC/nodeRequest registrations left in
// the root assembly after the workspace owners moved to taskworkspace/local.
// Behavior is covered in that package; this verifies the real node dispatches
// scratch, Space, resolve and create over the connection.
func TestWorkspaceRPCDispatch(t *testing.T) {
	home := testhome.ShortTempDir(t)
	state := filepath.Join(home, ".persona")
	t.Setenv("PERSONA_HOME", state)
	host := startFileNode(t, home)

	// scratch prepare creates a managed directory under the node data dir.
	var scratch nodeproto.ScratchWorkspaceResult
	if err := host.call(nodeproto.MethodWorkspaceScratchPrepare,
		nodeproto.ScratchWorkspaceRequest{TodoID: "todo_dispatch1"}, &scratch); err != nil {
		t.Fatalf("workspace.scratch.prepare: %v", err)
	}
	if scratch.Path == "" || !scratch.Created {
		t.Fatalf("unexpected scratch result: %+v", scratch)
	}
	if st, err := os.Stat(scratch.Path); err != nil || !st.IsDir() {
		t.Fatalf("scratch path %q not a directory: %v", scratch.Path, err)
	}

	// Space prepare needs an existing Space data directory.
	space := filepath.Join(state, "tracks", "example-space")
	if err := os.MkdirAll(space, 0o700); err != nil {
		t.Fatal(err)
	}
	var spaceRes nodeproto.SpaceWorkspaceResult
	if err := host.call(nodeproto.MethodWorkspaceSpacePrepare, nodeproto.SpaceWorkspaceRequest{
		TodoID: "todo_space1", Slug: "example-space", SpaceDir: space, TargetSubpath: "trips",
	}, &spaceRes); err != nil {
		t.Fatalf("workspace.space.prepare: %v", err)
	}
	if spaceRes.Path == "" {
		t.Fatalf("empty space result: %+v", spaceRes)
	}
	if st, err := os.Stat(spaceRes.Path); err != nil || !st.IsDir() {
		t.Fatalf("space path %q not a directory: %v", spaceRes.Path, err)
	}

	// workspace.resolve is a raw nodeRequest and returns the canonical folder.
	proj := filepath.Join(home, "project")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	var resolved proto.Workspace
	if err := host.call("workspace.resolve", map[string]any{"path": proj}, &resolved); err != nil {
		t.Fatalf("workspace.resolve: %v", err)
	}
	if resolved.Source != "directory" || resolved.Cwd == "" {
		t.Fatalf("unexpected resolved workspace: %+v", resolved)
	}

	// workspace.create creates a plain directory project (no native app).
	created := filepath.Join(home, "new-project")
	var project proto.Workspace
	if err := host.call("workspace.create", map[string]any{
		"path": created, "name": "New Project", "create_directory": true,
	}, &project); err != nil {
		t.Fatalf("workspace.create: %v", err)
	}
	if project.Source != "directory" {
		t.Fatalf("unexpected created project: %+v", project)
	}
	if st, err := os.Stat(created); err != nil || !st.IsDir() {
		t.Fatalf("created project dir missing: %v", err)
	}
}
