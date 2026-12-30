package node

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/fakeexe"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
)

func TestCodexUsageRefreshWithNPMCodex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("npm uses a POSIX shebang launcher on Unix")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name        string
		serviceNode bool
	}{
		{name: "paired Node.js"},
		{name: "Node.js already on PATH", serviceNode: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			prefix := filepath.Join(home, ".nvm", "versions", "node", "v22.0.0")
			cliPath := filepath.Join(prefix, "lib", "node_modules", "@openai", "codex", "bin", "codex.js")
			if err := os.MkdirAll(filepath.Dir(cliPath), 0o755); err != nil {
				t.Fatal(err)
			}
			cli := fakeexe.Write(t, cliPath, "#!/usr/bin/env node\n")
			bin := filepath.Join(prefix, "bin")
			mkdir(t, bin)
			npmLauncher := filepath.Join(bin, "codex")
			if err := os.Symlink(cli, npmLauncher); err != nil {
				t.Fatal(err)
			}
			localBin := filepath.Join(home, ".local", "bin")
			mkdir(t, localBin)
			if err := os.Symlink(npmLauncher, filepath.Join(localBin, "codex")); err != nil {
				t.Fatal(err)
			}
			serviceBin := filepath.Join(home, "service-bin")
			mkdir(t, serviceBin)
			if tc.serviceNode {
				fakeexe.Write(t, filepath.Join(serviceBin, "node"), "#!/bin/sh\n[ \"$2\" = app-server ] || exit 1\nexec "+shellQuote(binary)+" -test.run='^TestFakeCodexUsageApp$'")
				fakeexe.Write(t, filepath.Join(bin, "node"), "#!/bin/sh\nexit 1\n")
			} else {
				fakeexe.Write(t, filepath.Join(bin, "node"), "#!/bin/sh\n[ \"$2\" = app-server ] || exit 1\nexec "+shellQuote(binary)+" -test.run='^TestFakeCodexUsageApp$'")
			}

			t.Setenv("HOME", home)
			t.Setenv("PATH", serviceBin)
			t.Setenv("PERSONA_NODEJS", "")
			t.Setenv("PERSONA_TEST_CODEX_USAGE_APP", "1")
			n := &Node{home: home, dir: t.TempDir()}
			n.quotaWindows().SetCodexCLI(func() (string, error) { return agentExecutable("codex") })
			mkdir(t, n.codexHome())
			const accountID = "fixture-npm-account"
			writeCodexUsageReply(t, n.codexHome(), fmt.Sprintf(`{"accountId":%q,
				"rateLimits":{"planType":"pro","primary":{"usedPercent":42,"windowDurationMins":10080}}}`, accountID))

			n.quotaWindows().Refresh(t.Context(), orchestrator.Scheduled)
			snap := n.quotaWindows().Snapshot()
			if len(snap.Accounts) != 1 {
				t.Fatalf("expected one account from npm Codex, got %+v", snap)
			}
			account := snap.Accounts[0]
			if account.AccountKey != usagequota.HashKey(accountID) || len(account.Windows) != 1 || account.Windows[0].UsedPercent != 42 {
				t.Fatalf("expected account-bound usage, got %+v", account)
			}
			if got := os.Getenv("PATH"); got != serviceBin {
				t.Fatalf("poll changed the node's PATH to %q", got)
			}
		})
	}
}

func writeCodexUsageReply(t *testing.T, home, result string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, "fixture-usage-result"), []byte(result), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFakeCodexUsageApp(t *testing.T) {
	if os.Getenv("PERSONA_TEST_CODEX_USAGE_APP") == "" {
		return
	}
	home := os.Getenv("CODEX_HOME")
	scanner := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	var initialized bool
	for scanner.Scan() {
		var message struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
			t.Fatal(err)
		}
		switch message.Method {
		case "initialize":
			_ = out.Encode(map[string]any{"id": message.ID, "result": map[string]any{}})
		case "initialized":
			initialized = true
		case "account/rateLimits/read":
			if p := os.Getenv("HTTPS_PROXY"); p != "" {
				_ = os.WriteFile(filepath.Join(home, "fixture-usage-https-proxy"), []byte(p), 0o600)
			}
			var params map[string]bool
			if err := json.Unmarshal(message.Params, &params); err != nil || !initialized || !params["excludeResetCreditDetails"] {
				t.Fatal("unexpected usage request")
			}
			body, err := os.ReadFile(filepath.Join(home, "fixture-usage-result"))
			if err != nil {
				t.Fatal(err)
			}
			if string(body) == "block" {
				if err := os.WriteFile(filepath.Join(home, "fixture-usage-started"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				continue
			}
			_ = out.Encode(map[string]any{"id": message.ID, "result": json.RawMessage(body)})
		default:
			t.Fatalf("unexpected app-server method %q", message.Method)
		}
	}
}
