package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const nodeDirEnv = "DRILL_NODE_DIR"

// playNode is this test binary run as ssh by a real manager: the computer, whose state is the files of dir, so that it
// outlives the manager. A real node's process does too; here only what it remembers matters. It returns the exit code.
func playNode(dir string, args []string) int {
	command := strings.Join(args, " ")
	if !strings.HasSuffix(command, "node --stdio") {
		if strings.HasSuffix(command, " true") {
			return 0
		}
		return 1
	}
	exists := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	p := rpc.New("n", os.Stdout)
	p.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var in struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
			OnceID    string `json:"once_id"`
		}
		_ = json.Unmarshal(raw, &in)
		at := time.Now().UTC()
		var rows []proto.Session
		for _, id := range []string{"conv_main", "side"} {
			rows = append(rows, proto.Session{SessionID: id, Title: id, Assistant: true, Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: at.Add(-time.Hour)})
		}
		switch method {
		case "node.info":
			return proto.NodeInfo{Protocol: nodeproto.Version, ProtocolMin: nodeproto.MinManagerVersion, ModelConfiguration: true,
				Capabilities: append([]string{nodeproto.MachineUID}, nodeproto.Required...), Hostname: "drill", OS: "linux", Arch: "amd64",
				Home: "/home/drill", Version: "dev", Program: nodeproto.ProgramPersonad, MachineUID: "relay-crash-drill"}, nil
		case "sessions.list":
			return map[string]any{"sessions": rows}, nil
		case "session.items":
			if exists("unreadable") {
				return nil, &rpc.Error{Code: "internal", Message: "the transcript is not loaded yet"}
			}
			items := []proto.Item{}
			for _, it := range readTook(dir) {
				if it.Session == in.SessionID {
					items = append(items, it.Item)
				}
			}
			return map[string]any{"items": items}, nil
		case "assistant.send", "session.send":
			receipt := "receipt-" + in.OnceID
			if in.OnceID != "" && exists(receipt) {
				return map[string]any{"ok": true, "session_id": in.SessionID}, nil
			}
			_ = os.WriteFile(filepath.Join(dir, receipt), nil, 0o600)
			line, _ := json.Marshal(tookLine{in.SessionID, proto.Item{Seq: len(readTook(dir)) + 1, Role: "user", Kind: proto.KindText, Text: in.Text, TS: at}})
			f, err := os.OpenFile(filepath.Join(dir, "took"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return nil, err
			}
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
			if exists("hold") { // the driver stops the process that asked, by its id, before it hears
				_ = os.WriteFile(filepath.Join(dir, "asked-by.tmp"), []byte(strconv.Itoa(os.Getppid())), 0o600)
				_ = os.Rename(filepath.Join(dir, "asked-by.tmp"), filepath.Join(dir, "asked-by"))
				select {}
			}
			return map[string]any{"ok": true, "session_id": in.SessionID}, nil
		}
		return map[string]any{}, nil
	}
	_ = p.Serve(context.Background(), os.Stdin)
	return 0
}

// tookLine is a message a conversation was given.
type tookLine struct {
	Session string
	Item    proto.Item
}

func readTook(dir string) (items []tookLine) {
	raw, _ := os.ReadFile(filepath.Join(dir, "took"))
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var it tookLine
		if len(line) > 0 && json.Unmarshal(line, &it) == nil {
			items = append(items, it)
		}
	}
	return items
}
