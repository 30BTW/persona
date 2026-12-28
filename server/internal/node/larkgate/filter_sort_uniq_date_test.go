package larkgate

import (
	"testing"

	"pgregory.net/rapid"
)

func TestIsLarkFilterRejectsUnsafeSortUniqDateReads(t *testing.T) {
	gates := olGate("")
	dir := t.TempDir()

	unsafe := []struct {
		name  string
		words []string
		cmd   string
	}{
		{"sort files0-from equals", []string{"sort", "--files0-from=/etc/passwd"}, `sort --files0-from=/etc/passwd`},
		{"sort files0-from separate", []string{"sort", "--files0-from", "/etc/passwd"}, `sort --files0-from /etc/passwd`},
		{"sort files0-from abbrev", []string{"sort", "--fil=/etc/passwd"}, `sort --fil=/etc/passwd`},
		{"sort random-source equals", []string{"sort", "--random-source=~/.ssh/id_rsa"}, `sort --random-source=~/.ssh/id_rsa`},
		{"sort random-source separate", []string{"sort", "--random-source", ".env"}, `sort --random-source .env`},
		{"sort random-source abbrev", []string{"sort", "--random-sou=/etc/passwd"}, `sort --random-sou=/etc/passwd`},
		{"sort sensitive ssh key", []string{"sort", "~/.ssh/id_rsa"}, `sort ~/.ssh/id_rsa`},
		{"sort sensitive dotenv", []string{"sort", "-u", ".env"}, `sort -u .env`},
		{"sort sensitive hub json", []string{"sort", "~/.persona/hub.json"}, `sort ~/.persona/hub.json`},
		{"sort end-of-options dotenv", []string{"sort", "--", ".env"}, `sort -- .env`},
		{"sort traversal path", []string{"sort", "../secrets.txt"}, `sort ../secrets.txt`},
		{"uniq sensitive ssh key", []string{"uniq", "~/.ssh/id_rsa"}, `uniq ~/.ssh/id_rsa`},
		{"uniq sensitive dotenv", []string{"uniq", "-c", ".env"}, `uniq -c .env`},
		{"uniq sensitive hub json", []string{"uniq", "~/.persona/hub.json"}, `uniq ~/.persona/hub.json`},
		{"uniq end-of-options dotenv", []string{"uniq", "--", ".env"}, `uniq -- .env`},
		{"date batch file short", []string{"date", "-f", "~/.ssh/id_rsa"}, `date -f ~/.ssh/id_rsa`},
		{"date batch file joined", []string{"date", "-f/etc/passwd"}, `date -f/etc/passwd`},
		{"date batch file long", []string{"date", "--file=/etc/passwd"}, `date --file=/etc/passwd`},
		{"date batch file long separate", []string{"date", "--file", "/etc/passwd"}, `date --file /etc/passwd`},
		{"date batch file abbrev", []string{"date", "--fi=/etc/passwd"}, `date --fi=/etc/passwd`},
		{"date reference sensitive short", []string{"date", "-r", "~/.ssh/id_rsa"}, `date -r ~/.ssh/id_rsa`},
		{"date reference sensitive joined", []string{"date", "-r.env"}, `date -r.env`},
		{"date reference sensitive long", []string{"date", "--reference=~/.persona/hub.json"}, `date --reference=~/.persona/hub.json`},
		{"date reference sensitive abbrev", []string{"date", "--ref=.env"}, `date --ref=.env`},
		{"date reference sensitive abbrev separate", []string{"date", "--ref", ".env"}, `date --ref .env`},
	}

	for _, tc := range unsafe {
		t.Run("unsafe/"+tc.name, func(t *testing.T) {
			if IsLarkFilter(tc.words) {
				t.Errorf("IsLarkFilter(%q) = true, want false", tc.words)
			}
			pipeline := `ex GET /health | ` + tc.cmd
			v := classifyLark(pipeline, gates, dir, nil)
			if !v.Other {
				t.Errorf("classifyLark(%q).Other = false, want true (%+v)", pipeline, v)
			}
			if larkLoneGateCall(pipeline, gates) {
				t.Errorf("larkLoneGateCall(%q) = true, want false", pipeline)
			}
			if larkFilterSubstitution(tc.cmd) {
				t.Errorf("larkFilterSubstitution(%q) = true, want false", tc.cmd)
			}
		})
	}

	benign := []struct {
		name  string
		words []string
	}{
		{"sort stdin", []string{"sort", "-u", "-k", "2,2", "-t", ","}},
		{"sort safe file", []string{"sort", "-u", "/tmp/report.txt"}},
		{"sort field separator long", []string{"sort", "--field-separator=,", "-k", "1,1"}},
		{"sort random-sort long", []string{"sort", "--random-sort"}},
		{"sort dash stdin", []string{"sort", "-"}},
		{"uniq safe file", []string{"uniq", "-c", "-f", "1", "/tmp/report.txt"}},
		{"uniq dash stdin", []string{"uniq", "-"}},
		{"date unix epoch", []string{"date", "-u", "-r", "1700000000", "+%Y-%m-%d"}},
		{"date bsd -j -f format", []string{"date", "-j", "-f", "%Y-%m-%d", "2026-01-01", "+%s"}},
		{"date iso", []string{"date", "-u", "-Iseconds"}},
	}

	for _, tc := range benign {
		t.Run("benign/"+tc.name, func(t *testing.T) {
			if !IsLarkFilter(tc.words) {
				t.Errorf("IsLarkFilter(%q) = false, want true", tc.words)
			}
		})
	}
}

func TestIsLarkFilterRejectsSensitivePathsSortUniqDateProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		secret := rapid.SampledFrom([]string{
			"~/.ssh/id_rsa",
			"~/.ssh/id_ed25519",
			".env",
			".env.local",
			"~/.persona/hub.json",
			"~/.aws/credentials",
			"../secret.key",
			"/etc/shadow",
		}).Draw(t, "secret")
		kind := rapid.SampledFrom([]string{"sort_pos", "sort_dd", "sort_files0", "sort_rand", "uniq_pos", "uniq_dd", "date_f", "date_file", "date_r", "date_ref"}).Draw(t, "kind")
		var words []string
		switch kind {
		case "sort_pos":
			words = []string{"sort", "-u", secret}
		case "sort_dd":
			words = []string{"sort", "--", secret}
		case "sort_files0":
			words = []string{"sort", "--files0-from=" + secret}
		case "sort_rand":
			words = []string{"sort", "--random-source", secret}
		case "uniq_pos":
			words = []string{"uniq", "-c", secret}
		case "uniq_dd":
			words = []string{"uniq", "--", secret}
		case "date_f":
			words = []string{"date", "-f", secret}
		case "date_file":
			words = []string{"date", "--file=" + secret}
		case "date_r":
			words = []string{"date", "-r", secret}
		case "date_ref":
			words = []string{"date", "--reference=" + secret}
		}
		if IsLarkFilter(words) {
			t.Fatalf("IsLarkFilter(%q) = true, want false", words)
		}
	})
}
