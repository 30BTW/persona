package nodecmd

import (
	"context"
	"log"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeupdate"
)

// Only the child execs. The original install name changes after the
// acknowledgement, when it is too late to resume the old listener.
func TestResidentExecUsesCheckedImage(t *testing.T) {
	const child = "resident-exec-child"
	if os.Args[len(os.Args)-1] != child {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestResidentExecUsesCheckedImage$", "--", child)
		tmp, err := os.MkdirTemp("", "ri")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(tmp)
		cmd.Env = append(cmd.Environ(), "TMPDIR="+tmp)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "checked-image-ran") {
			t.Fatalf("exec: %v %s", err, out)
		}
		return
	}
	shortResidentHome(t)
	tr, err := node.OpenResidentTransport(t.Context(), node.DefaultLocalConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	path := residentCheckFixture(t, true)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body = []byte(strings.Replace(string(body), "#!/bin/sh\n", "#!/bin/sh\nif [ \"$1\" != node-update-check ]; then echo checked-image-ran; exit 0; fi\n", 1))
	if err := os.WriteFile(path, body, 0700); err != nil {
		t.Fatal(err)
	}
	u := nodeupdate.NewForTest("old", path, func(string) {}, nodeupdate.Options{Supervised: true})
	defer u.Close()
	p := residentHandoverPlan{updater: u, reload: &node.ResidentReload{}, transport: tr, logger: log.Default(), program: "personad", announce: func(context.Context) error { return nil }}
	files, ok, stop := p.attempt(t.Context(), "deployment", "")
	if !ok || stop || files == nil {
		t.Fatal("stable target was refused")
	}
	defer files.Close()
	if err := os.Rename(residentCheckFixture(t, false), path); err != nil {
		t.Fatal(err)
	}
	t.Fatal(files.exec())
}
