//go:build unix

package node

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/resident/residenttest"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/osproc"
)

// TestSocketExecChild is re-entered via syscall.Exec. It uses the production
// transport and request handlers while leaving acceptance under test control.
func TestSocketExecChild(t *testing.T) {
	version := os.Getenv("PERSONA_TEST_SOCKET_EXEC")
	if version == "" {
		return
	}
	osproc.SealInherited()
	var legacyTicket string
	if version == "legacy" {
		legacyTicket = os.Getenv(residentSocketsEnv)
		if err := os.Unsetenv(residentSocketsEnv); err != nil {
			t.Fatal(err)
		}
	}
	tr := openTestResident(t)
	if legacyTicket != "" {
		adoptLegacySocketFixture(t, tr, legacyTicket)
	}
	if os.Getenv(residentHandoverEnv) != "" || os.Getenv(residentSocketsEnv) != "" {
		t.Fatal("handover ticket would reach another child")
	}
	hook := takeSocket(t, tr.sockets, nodeclient.SocketPath())
	rt := takeSocket(t, tr.sockets, RuntimeSocketPath())
	rh := testRuntimeHost(t, version, "")
	rh.logger = log.New(io.Discard, "", 0)
	n := &Node{Version: version, logger: rh.logger, runtimes: rh.reg}
	fmt.Printf("ready %s %d\n", version, os.Getpid())

	var files *ResidentFiles
	input := bufio.NewScanner(os.Stdin)
	for input.Scan() {
		fields := strings.Fields(input.Text())
		switch fields[0] {
		case "prepare":
			check := nodeupdate.Check{SocketHandover: true, SocketHandoverIdentity: fields[1] == "identity"}
			var err error
			files, err = tr.PrepareExec(check)
			if err != nil {
				t.Fatal(err)
			}
			defer files.Close()
			fmt.Printf("prepared %t %t\n", files.sockets[0].file != nil, files.sockets[1].file != nil)
		case "exec":
			if err := os.Setenv("PERSONA_TEST_SOCKET_EXEC", fields[1]); err != nil {
				t.Fatal(err)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			t.Fatalf("exec returned: %v", files.Exec(self, os.Args, os.Environ()))
		case "serve":
			count, err := strconv.Atoi(fields[2])
			if err != nil {
				t.Fatal(err)
			}
			switch fields[1] {
			case "hook":
				serveQueued(t, hook.ln, count, nil, func(c net.Conn) { n.serveHookConn(t.Context(), c, hook) })
			case "runtime":
				serveQueued(t, rt.ln, count, nil, func(c net.Conn) { rh.serve(t.Context(), c) })
			case "attach":
				serveQueued(t, tr.sockets.binding(tr.config.AttachPath).ln, count, isQueuedAttachClient, func(c net.Conn) {
					_, _ = fmt.Fprintln(c, version)
				})
			default:
				t.Fatalf("unexpected listener %s", fields[1])
			}
			fmt.Println("served")
		case "quit":
			return
		default:
			t.Fatalf("unexpected child command %v", fields)
		}
	}
	t.Fatalf("input ended before quit: %v", input.Err())
}

// The predecessor's optional ticket accepts only decimal descriptors. This
// fixture models that receiver while using the same attach ticket and real fds.
func adoptLegacySocketFixture(t *testing.T, tr *ResidentTransport, ticket string) {
	t.Helper()
	parts := strings.Split(ticket, ":")
	paths := tr.config.handedPaths()
	if len(parts) != 3 || parts[0] != strconv.Itoa(os.Getpid()) {
		t.Fatalf("invalid legacy ticket %q", ticket)
	}
	for i, field := range parts[1:] {
		fd, err := strconv.Atoi(field)
		if err != nil || fd <= 2 {
			t.Fatalf("legacy image expected a bare descriptor, received %q", field)
		}
		f := os.NewFile(uintptr(fd), "legacy-socket")
		ln, err := osproc.FileListener(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		ul := ln.(*osproc.UnixListener)
		ul.SetUnlinkOnClose(false)
		path := paths[i]
		tr.sockets.installLocked(&socketBinding{path: path, ln: ul, boundFileInfo: socketFile(t, path)})
	}
}

func TestSocketExecKeepsHealthyBacklogs(t *testing.T) {
	shortHome(t)
	execSockets.SocketExecKeepsHealthyBacklogs(t)
}

func TestSocketExecMixedVersions(t *testing.T) { shortHome(t); execSockets.SocketExecMixedVersions(t) }

func TestSocketExecRepairsReplacedAttachSocket(t *testing.T) {
	shortHome(t)
	execSockets.SocketExecRepairsReplacedAttachSocket(t)
}

var execSockets = residenttest.Sockets{AttachPath: AttachSocketPath, RuntimePath: RuntimeSocketPath, WaitFor: waitFor}

const queuedAttach = residenttest.QueuedAttach

var (
	socketFile            = residenttest.SocketFile
	fixtureSocket         = residenttest.FixtureSocket
	holdSocketEntry       = residenttest.HoldSocketEntry
	queueSocketClient     = residenttest.QueueSocketClient
	replaceWithDeadSocket = residenttest.ReplaceWithDeadSocket
	listenAt              = residenttest.ListenAt
	deadAt                = residenttest.DeadAt
	sendLine              = residenttest.SendLine
	acceptLine            = residenttest.AcceptLine
	dupForExec            = residenttest.DupForExec
	serveQueued           = residenttest.ServeQueued
	isQueuedAttachClient  = residenttest.IsQueuedAttachClient
)
