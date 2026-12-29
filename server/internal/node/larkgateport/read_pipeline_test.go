package larkgateport

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func testInboxPipelineGates() []proto.CommandGate {
	return []proto.CommandGate{{
		Command: "example-api",
		Script:  "example/scripts/api.sh",
		Title:   "Example",
	}}
}

func testValidTimeout(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func TestReadFormattingPipelineRejectsUnsafeFilterArgs(t *testing.T) {
	gates := testInboxPipelineGates()
	cases := []struct {
		name string
		cmd  string
		want bool
	}{
		// Legitimate stdin-only formatting stages stay allowed.
		{name: "jq field projection", cmd: `example-api GET /accounts | jq -r '.accounts[] | .status'`, want: true},
		{name: "jq tsv projection", cmd: `timeout 30 example-api GET /accounts?fresh=1 2>&1 | jq -r '(.accounts // .data // .)[] | [(.status // .state), .used_pct, .reset_at] | @tsv' 2>&1 | tail -30`, want: true},
		{name: "head count", cmd: `example-api GET /accounts | head -5`, want: true},
		{name: "head lines flag", cmd: `example-api GET /accounts | head -n 10`, want: true},
		{name: "tail count", cmd: `example-api GET /accounts | tail -n +2`, want: true},
		{name: "grep pattern", cmd: `example-api GET /accounts | grep -i -E 'active|ok'`, want: true},
		{name: "cut fields", cmd: `example-api GET /accounts | cut -d: -f1,2`, want: true},
		{name: "cut long flags", cmd: `example-api GET /accounts | cut --only-delimited --delimiter=, --fields=1-3`, want: true},
		{name: "cut output delimiter", cmd: `example-api GET /accounts | cut -s -f 1 --output-delimiter=' '`, want: true},
		{name: "tr two sets", cmd: `example-api GET /accounts | tr a b`, want: true},
		{name: "tr delete single set", cmd: `example-api GET /accounts | tr -d '\r'`, want: true},
		{name: "tr complement squeeze", cmd: `example-api GET /accounts | tr -cs 'a-z' '\n'`, want: true},
		{name: "wc lines", cmd: `example-api GET /accounts | wc -l`, want: true},
		{name: "column table", cmd: `example-api GET /accounts | column -t -s ,`, want: true},

		// Unsafe arguments on allowed filter names must fail closed.
		{name: "jq env lookup", cmd: `example-api GET /accounts | jq -r env`, want: false},
		{name: "jq ENV variable", cmd: `example-api GET /accounts | jq -r '$ENV'`, want: false},
		{name: "jq rawfile read", cmd: `example-api GET /accounts | jq --rawfile s /etc/passwd -n '$s'`, want: false},
		{name: "jq slurpfile read", cmd: `example-api GET /accounts | jq --slurpfile s /etc/passwd -n '$s'`, want: false},
		{name: "jq filter file", cmd: `example-api GET /accounts | jq -f /tmp/filter.jq`, want: false},
		{name: "jq positional file", cmd: `example-api GET /accounts | jq . /etc/passwd`, want: false},
		{name: "jq library path", cmd: `example-api GET /accounts | jq -L /tmp .`, want: false},
		{name: "head file operand", cmd: `example-api GET /accounts | head -n 100 /etc/passwd`, want: false},
		{name: "tail file operand", cmd: `example-api GET /accounts | tail -n +1 /etc/passwd`, want: false},
		{name: "tail follow flag", cmd: `example-api GET /accounts | tail -f`, want: false},
		{name: "grep file operand", cmd: `example-api GET /accounts | grep "" /etc/passwd`, want: false},
		{name: "grep pattern file", cmd: `example-api GET /accounts | grep -f /etc/passwd`, want: false},
		{name: "cut file operand", cmd: `example-api GET /accounts | cut -f 1 /etc/passwd`, want: false},
		{name: "cut file after double dash", cmd: `example-api GET /accounts | cut -f 1 -- /etc/passwd`, want: false},
		{name: "cut missing flag value", cmd: `example-api GET /accounts | cut -f`, want: false},
		{name: "cut unknown option", cmd: `example-api GET /accounts | cut --unknown -f 1`, want: false},
		{name: "wc file operand", cmd: `example-api GET /accounts | wc /etc/passwd`, want: false},
		{name: "wc files0-from", cmd: `example-api GET /accounts | wc --files0-from=/etc/passwd`, want: false},
		{name: "column file operand", cmd: `example-api GET /accounts | column /etc/passwd`, want: false},
		{name: "column table file operand", cmd: `example-api GET /accounts | column -t /etc/passwd`, want: false},
		{name: "tr extra operand", cmd: `example-api GET /accounts | tr a b c`, want: false},
		{name: "tr unknown option", cmd: `example-api GET /accounts | tr --unknown a b`, want: false},
		{name: "tr no operands", cmd: `example-api GET /accounts | tr -d`, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadFormattingPipeline(tc.cmd, gates, testValidTimeout); got != tc.want {
				t.Fatalf("ReadFormattingPipeline(%q) = %v, want %v", tc.cmd, got, tc.want)
			}
		})
	}
}

func TestReadFormattingPipelineRejectsFileOperandsProperty(t *testing.T) {
	gates := testInboxPipelineGates()
	filterPrefixes := []string{
		"jq .",
		"head -n 5",
		"tail -n 5",
		"grep ok",
		"cut -f 1",
		"wc -l",
		"column -t",
	}
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom(filterPrefixes).Draw(rt, "prefix")
		seg := rapid.StringMatching(`[a-z0-9._-]{1,12}`).Draw(rt, "seg")
		dir := rapid.SampledFrom([]string{"/etc/", "/tmp/", "./", ""}).Draw(rt, "dir")
		file := dir + seg
		if file == "." || file == ".." {
			file = "/etc/passwd"
		} else if file[0] == '-' {
			file = "./" + file
		}
		cmd := "example-api GET /accounts | " + prefix + " " + file
		if ReadFormattingPipeline(cmd, gates, testValidTimeout) {
			rt.Fatalf("ReadFormattingPipeline accepted file operand: %q", cmd)
		}
	})
}
