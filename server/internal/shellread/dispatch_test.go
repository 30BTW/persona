package shellread

import "testing"

func TestStaticDispatch(t *testing.T) {
	for _, s := range []string{"./tool --help", "/tmp/x --help", "~/bin/run --version", "tool --help > out", "tool --help $(touch x)", "tool $FLAGS", "cat x &", "(ls)", "while true;do ls;done", "LANG=x bash -c 'echo hi' > out", "PATH=x cat x", "f(){ ls; }", "tool <input"} {
		if Static(s) {
			t.Errorf("accepted %q", s)
		}
	}
	for _, s := range []string{"LANG=C LC_ALL=C NO_COLOR=1 tool help status", "TZ=UTC CLICOLOR=0 grep x | head -n 1"} {
		if !Static(s) {
			t.Errorf("rejected %q", s)
		}
	}
}
func TestMetadataShapes(t *testing.T) {
	for want, lines := range map[bool][]string{true: {"tool --version", "gh -V", "gh a b c --help", "docker ps -h", "kubectl help get pods", "python3 --help"}, false: {"tool -V", "tool help", "tool help a b", "tool a -h", "tool a --help", "shutdown -h", "halt -h", "reboot --version", "kill -h", "sudo --help", "sh -c id", "env --help", "python3 help run", "node -h", "op --help", "git help checkout", "tool help a b c", "tool --help extra", "ls -h", "sort -h", "df -h"}} {
		for _, line := range lines {
			w, ok := SplitStatic(line)
			if !ok || MetadataQuery(w[0]) != want {
				t.Errorf("%s want %t", line, want)
			}
		}
	}
}

func TestStaticHomeExpansion(t *testing.T) {
	for _, line := range []string{"echo ~root", "gh api ~/.ssh/id_rsa", "cat ~", "LANG=~root cat f"} {
		if Static(line) {
			t.Errorf("accepted %s", line)
		}
	}
	for _, line := range []string{"echo '~root'", "echo \"~root\"", "echo \\~root", "git diff HEAD~1"} {
		if !Static(line) {
			t.Errorf("rejected %s", line)
		}
	}
	if !Command("echo ~root") {
		t.Error("permission card grammar unexpectedly changed")
	}
}

func TestContainerAndKubeOptions(t *testing.T) {
	for want, lines := range map[bool][]string{
		true: {
			"docker stats --no-stream", "docker logs --since 10m --tail=20 app", "docker logs --since=2025-01-01T12:00:00Z app",
			"docker ps --format '{{.ID}} | {{.Names}}'", "docker inspect --format '{{.State.Status}}' app", "docker inspect --format='{{.Name}}' app",
			"kubectl get pods -n demo -o wide", "kubectl logs app --since=5m --tail 10", "kubectl get pods,services -A",
		},
		false: {
			"docker stats", "docker stats --no-stream=false", "docker logs --since", "docker logs --since bad app", "docker logs --tail app", "docker logs --tail -1 app",
			"docker ps --format", "docker ps --format '{{.ID}} {{json .Config.Env}}'", "docker inspect app", "docker inspect --format '{{.Config.Env}}' app",
			"docker inspect --format '{{.Mounts}}' app", "docker inspect --format '{{json .}}' app", "docker inspect --format '{{.Name}}' --format '{{.Env}}' app",
			"kubectl get externalsecrets -o yaml", "kubectl get sealedsecrets -A", "kubectl get vaultsecrets", "kubectl get pods,SealedSecrets", "kubectl get sec/x",
			"kubectl logs app --tail bad", "kubectl logs app --since", "kubectl get pods -n", "kubectl get pods -o", "kubectl get pods -o --raw", "kubectl get pods -o GoTemplateFile=x",
		},
	} {
		for _, line := range lines {
			w, ok := SplitStatic(line)
			if !ok || (ContainerQuery(w[0]) || KubeQuery(w[0])) != want {
				t.Errorf("%q want %t", line, want)
			}
		}
	}
}
