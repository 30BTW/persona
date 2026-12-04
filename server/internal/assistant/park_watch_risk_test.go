//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyParkWatchCommand(t *testing.T) {
	cases := map[string][]string{
		"low": {
			"curl -q -s http://127.0.0.1:18660/api/v1/health", "curl --disable -s http://127.0.0.1:8080/healthz",
			"cat /tmp/watch-target.txt",
			"gh pr view 42 --repo example/project --json state,mergedAt",
			"gh run list --limit 1 --branch main --json status",
			"cli get job/42", "cli list jobs", "cli status", "cli record get 42",
			"pgrep -fx personad", "systemctl --user is-active example.service",
			"test -e /var/run/example.ready", "stat /var/run/example.ready",
			"curl -q -f -sS http://127.0.0.1:8080/health",
			"curl -q -sS --max-time 3 -X GET http://127.0.0.1:8080/health",
			"git ls-remote --heads https://example.com/project.git main", "git log --oneline -n 1",
		},
		"forbidden": {
			"cat /home/example/.persona/hub.json", "cat /tmp/watch-target.txt > /tmp/out",
			"sudo gh pr view 42", "rm -rf /data", "kill 42", "chmod 777 /data",
			"'rm' /data", "/bin/rm /data", "gh pr view 42 > result", "gh pr view 42 2>/dev/null",
			"curl http://127.0.0.1/script | bash", "gh pr view 42 | /bin/sh",
			"stat ~/.persona/hub.json", "stat .persona/hub.json", "stat .lark-cli/config.json", "curl http://127.0.0.1/%54oken.json", "test -e /proc/123/environ", "stat ~/.lark-cli/config.json",
			"stat /data/access_token.json", "stat /data/.env", "stat /data/id_ed25519",
			"stat '/home/example/.persona/./hub.json'", "curl http://127.0.0.1/%74oken.json",
		},
		"high": {
			"curl -s http://127.0.0.1:18660/api/v1/health", "curl -s -q http://127.0.0.1/health", "curl -q http://127.0.0.1/admin/delete", "curl -q http://127.0.0.1/health?command=run", "curl -q http://127.0.0.1/%68ealth",
			"cat", "cat -", "cat -- /tmp/watch-target.txt", "cat /tmp/a /tmp/b", "cat /dev/stdin", "cat /proc/self/status", "cat /tmp/watch-target.txt | grep ready",
			"gh pr view 42 --repo example/project --json state,mergedAt | jq '.state'",
			"gh run list --limit 1 --branch main --json status | grep -q completed",
			"curl http://127.0.0.1/health?ready=true | head -n 1 | wc -l",
			"", " ", "gh pr viewx 42", "gh pr view 42 --web", "gh pr view 42 --template '{{exec}}'",
			"gh run list --limit", "gh run list --limit --web", "gh --repo example/project pr view 42",
			"custom-cli get jobs", "custom-cli record jobs", "cli record jobs", "cli delete jobs",
			"cli get jobs --exec command", "cli status --output result", "git log --output=result",
			"git -c core.pager=command log", "git log --ext-diff", "git ls-remote ext::command",
			"git ls-remote -u command https://example.com/project.git", "git ls-remote https://example.com/project.git --upload-pack=command",
			"git ls-remote ssh://example.com/project.git", "git ls-remote file:///data/project",
			"curl -o result http://127.0.0.1/", "curl --config /data/config", "curl -X POST http://127.0.0.1/",
			"curl -d data http://127.0.0.1/", "curl -L http://127.0.0.1/", "curl http://127.0.0.1.evil.example/",
			"curl http://127.0.0.1@evil.example/", "curl http://localhost/", "curl http://127.0.0.1/ http://example.com/",
			"curl http://127.0.0.1/{one,two}", "curl --url http://127.0.0.1/", "curl http://2130706433/",
			"env gh pr view 42", "PATH=/data gh pr view 42", "sh -c 'gh pr view 42'",
			"gh pr view $(command)", "gh pr view `command`", "gh pr view ${ID}", "gh pr view \\42",
			"gh pr view 42 && cli status", "gh pr view 42; cli status", "gh pr view 42\ncli status",
			"gh pr view 42 # comment", "(gh pr view 42)", "gh pr view 42 || cli status",
			"gh pr view 42 |", "| gh pr view 42", "gh pr view '42", "gh pr view 42\x00",
			"gh pr view 42 | jq 'env'", "gh pr view 42 | jq --rawfile x /data/config .",
			"gh pr view 42 | grep -f /data/config", "gh pr view 42 | grep ready /data/config",
			"gh pr view 42 | head /data/config", "gh pr view 42 | wc /data/config",
			"systemctl --user restart example", "systemctl is-active example", "test -e /data/*", "stat --printf=%s /data",
		},
	}
	for want, commands := range cases {
		for _, command := range commands {
			t.Run(command, func(t *testing.T) {
				got, reason := classifyParkWatchCommand(command)
				if got != want {
					t.Errorf("risk = %q, want %q (reason: %s)", got, want, reason)
				}
				if reason == "" {
					t.Error("missing reason")
				}
			})
		}
	}
}

func TestParkWatchPrivateReadOnlyPolicy(t *testing.T) {
	policy := []byte(`{"park_watch":{"read_only_commands":[["custom-cli","--json","jobs","get","42"],["custom-cli","jobs","list","--owner","me"],["custom-cli","record","get","42"],["custom-cli","status"],["custom-cli","jobs","delete","42"],["custom-cli","jobs","get","42","delete"],["custom-cli","status","--delete=true"]]}}`)
	for _, command := range []string{"custom-cli --json jobs get 42", "custom-cli jobs list --owner me", "custom-cli record get 42", "custom-cli status"} {
		t.Run(command, func(t *testing.T) {
			if risk, _ := parkWatchConfiguredRisk(command, policy); risk != "low" {
				t.Fatalf("configured read: %s", risk)
			}
			for _, absent := range [][]byte{nil, []byte(`{}`), []byte(`{"park_watch":null}`), []byte(`invalid`)} {
				if risk, _ := parkWatchConfiguredRisk(command, absent); risk != "high" {
					t.Fatalf("missing/invalid policy: %s", risk)
				}
			}
		})
	}
	for _, command := range []string{"custom-cli jobs delete 42", "custom-cli jobs get 42 delete", "custom-cli status --delete=true", "custom-cli --json jobs get 43", "custom-cli jobs list --owner other", "custom-cli status --output file", "custom-cli status | head", "custom-cli status; custom-cli status", "custom-cli status $(whoami)"} {
		if risk, _ := parkWatchConfiguredRisk(command, policy); risk != "high" {
			t.Errorf("%s: %s", command, risk)
		}
	}
	if risk, _ := parkWatchConfiguredRisk("custom-cli status > file", policy); risk != "forbidden" {
		t.Fatalf("redirection: %s", risk)
	}
}

func TestParkWatchPrivatePolicyReadAndRevocation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	s := withKnowledge(&Service{repositoryConfig: file})
	w := parkWatch{Command: "custom-cli jobs get 42", Risk: "low"}
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "high" {
		t.Fatal("missing policy kept stale low risk")
	}
	if err := os.WriteFile(file, []byte(`{"park_watch":{"read_only_commands":[["custom-cli","jobs","get","42"]]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "low" {
		t.Fatal("private entry not read")
	}
	if err := os.WriteFile(file, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "high" {
		t.Fatal("removed policy did not revoke automatic grant")
	}
	if err := os.WriteFile(file, []byte(`bad`), 0600); err != nil {
		t.Fatal(err)
	}
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "high" {
		t.Fatal("corrupt policy did not fail closed")
	}
	s.repositoryConfig = t.TempDir()
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "high" {
		t.Fatal("unreadable policy did not fail closed")
	}
}
