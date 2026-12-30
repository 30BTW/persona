package orchestrator

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestMain lets the test binary act as the fake Claude CLI subprocess that
// useFakeClaudeUsageCLI launches (the node root has its own copy for its
// integration tests).
func TestMain(m *testing.M) {
	if os.Getenv("PERSONA_TEST_CLAUDE_USAGE_CLI") == "1" {
		runFakeClaudeUsageCLI()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runFakeClaudeUsageCLI() {
	if os.Getenv("PERSONA_TEST_REQUIRE_WRAPPER") == "1" && os.Getenv("PERSONA_TEST_CLAUDE_WRAPPER") != "1" {
		os.Exit(1)
	}
	cfgEnv, set := os.LookupEnv("CLAUDE_CONFIG_DIR")
	dir := cfgEnv
	if !set {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	if _, err := os.Stat(filepath.Join(dir, "fixture-control")); err != nil {
		if h := os.Getenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR"); h != "" {
			dir = h
		}
	}
	val := "<unset>"
	if set {
		val = cfgEnv
	}
	_ = os.WriteFile(filepath.Join(dir, "fixture-config-dir-env"), []byte(val), 0o600)
	f, err := os.OpenFile(filepath.Join(dir, "fixture-count"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = f.WriteString("1\n")
		_ = f.Close()
	}

	args := os.Args
	// The --settings this invocation got, so a test can read what a directory's claude is started with. The file itself
	// lives in the probe's own temporary directory and is gone by the time the test looks.
	if i := slices.Index(args, "--settings"); i >= 0 && i+1 < len(args) {
		rec := map[string]any{"path": args[i+1]}
		if st, err := os.Stat(args[i+1]); err == nil {
			rec["mode"] = st.Mode().Perm().String()
		}
		if b, err := os.ReadFile(args[i+1]); err == nil {
			var s map[string]any
			if json.Unmarshal(b, &s) == nil {
				rec["settings"] = s
			}
		}
		if b, err := json.Marshal(rec); err == nil {
			if f, err := os.OpenFile(filepath.Join(dir, "fixture-settings"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				_, _ = f.Write(append(b, '\n'))
				_ = f.Close()
			}
		}
	}
	if slices.Contains(args, "/usage") {
		body, _ := os.ReadFile(filepath.Join(dir, "fixture-print"))
		_, _ = os.Stdout.Write(body)
		return
	}

	// As Claude Code does: sessions/<pid>.json while it runs, removed when it ends on its own (end of input), left
	// behind when it is killed.
	register := os.Getenv("PERSONA_TEST_CLAUDE_USAGE_REGISTER") == "1"
	if register {
		reg := filepath.Join(dir, "sessions", strconv.Itoa(os.Getpid())+".json")
		_ = os.MkdirAll(filepath.Dir(reg), 0o700)
		_ = os.WriteFile(reg, []byte(`{"pid":`+strconv.Itoa(os.Getpid())+`}`), 0o600)
		defer os.Remove(reg)
	}

	scanner := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var msg struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil || msg.Type != "control_request" {
			continue
		}
		switch msg.Request.Subtype {
		case "initialize":
			body, _ := os.ReadFile(filepath.Join(dir, "fixture-control"))
			if strings.TrimSpace(string(body)) == "init-crash" {
				os.Exit(1)
			}
			_ = out.Encode(map[string]any{
				"type": "control_response",
				"response": map[string]any{
					"subtype":    "success",
					"request_id": msg.RequestID,
					"response":   map[string]any{"account": map[string]any{"subscriptionType": "Claude Pro"}},
				},
			})
		case "get_usage":
			body, err := os.ReadFile(filepath.Join(dir, "fixture-control"))
			if err != nil {
				os.Exit(1)
			}
			switch strings.TrimSpace(string(body)) {
			case "block":
				_ = os.WriteFile(filepath.Join(dir, "fixture-started"), nil, 0o600)
				continue // stay blocked in scanner.Scan() until killed by cancel
			case "unsupported":
				_ = out.Encode(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "error",
						"request_id": msg.RequestID,
						"error":      "Unsupported control request subtype: get_usage",
					},
				})
				return
			default:
				_ = out.Encode(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "success",
						"request_id": msg.RequestID,
						"response":   json.RawMessage(body),
					},
				})
				if register {
					continue // wait for more input, as Claude Code does
				}
				return
			}
		}
	}
}
